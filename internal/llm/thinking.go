package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

// thinkingLimit is how long the server may take to say what a model accepts.
const thinkingLimit = 3 * time.Second

// ThinkingWarning says what is wrong with the reasoning_effort of the profile in
// use, or "" if nothing is, or nothing is known. It asks the server, with one
// request and only if a reasoning_effort is set, so it can take up to
// thinkingLimit. The model is not loaded for it.
//
// Only Ollama says what a model accepts. Any other server fails to answer the
// question, which is the same as not knowing.
func ThinkingWarning(ctx context.Context, cfg config.Config) string {
	m := cfg.Model
	if m.ReasoningEffort == "" {
		return ""
	}
	if m.API != config.APIOllama {
		if !strings.HasSuffix(strings.TrimRight(m.BaseURL, "/"), "/v1") {
			return "" // Ollama's address does
		}
		if _, other := m.ExtraBody["reasoning"]; other {
			return "" // Ollama goes by the effort in there
		}
	}
	ctx, cancel := context.WithTimeout(ctx, thinkingLimit)
	defer cancel()
	data, resp, err := post(ctx, nil, ollamaRoot(m.BaseURL)+"/api/show", os.Getenv(m.APIKeyEnv), map[string]string{"model": m.Name})
	if err != nil || !succeeded(resp.StatusCode) {
		return ""
	}
	var shown shownModel
	if json.Unmarshal(data, &shown) != nil {
		return ""
	}
	problem := shown.problem(m.API, m.ReasoningEffort)
	if problem == "" {
		return ""
	}
	which := ""
	if cfg.Profile != "" {
		which = "profile " + cfg.Profile + ": "
	}
	return fmt.Sprintf("%sreasoning_effort %q does not suit the model %q. %s", which, m.ReasoningEffort, m.Name, problem)
}

// ThinkingWarnings calls found with the warning for each profile that has one,
// or for the only model if there are no profiles. The servers are asked at the
// same time, found is called for one profile at a time, and all is done when it
// returns.
func ThinkingWarnings(ctx context.Context, cfg config.Config, found func(profile, warning string)) {
	all := []config.Config{cfg}
	if names := cfg.ProfileNames(); len(names) > 0 {
		all = nil
		for _, name := range names {
			if p, err := cfg.UseProfile(name); err == nil { // they were all checked when the config was read
				all = append(all, p)
			}
		}
	}
	var asking sync.WaitGroup
	var one sync.Mutex
	for _, cfg := range all {
		asking.Add(1)
		go func() {
			defer asking.Done()
			if warning := ThinkingWarning(ctx, cfg); warning != "" {
				one.Lock()
				defer one.Unlock()
				found(cfg.Profile, warning)
			}
		}()
	}
	asking.Wait()
}

// shownModel is the part of Ollama's answer to /api/show that is about thinking.
type shownModel struct {
	// Thinking is there since Ollama 0.35.0, for models it knows this of. Values
	// are what the request's think field may be: false, true and names of
	// levels. Only false means that the model does not think. Default is what
	// the model does when nothing is sent.
	Thinking *struct {
		Values  []any `json:"values"`
		Default any   `json:"default"`
	} `json:"thinking"`
	Capabilities []string `json:"capabilities"`
	// ModifiedAt is only there to tell Ollama from servers that imitate it, and
	// do not know whether their model thinks.
	ModifiedAt string `json:"modified_at"`
	Details    struct {
		Family string `json:"family"`
	} `json:"details"`
}

const doesNotThink = "It does not think, so Ollama either ignores the setting or refuses every request with it. Leave reasoning_effort out."

// problem says what the model accepts and what becomes of effort, if that is not
// what it says. How Ollama treats each value is in its ResolveThinking and, for
// the OpenAI-compatible API, ThinkingFromReasoningEffort.
func (s *shownModel) problem(api, effort string) string {
	if s.Thinking == nil || !s.valid() {
		if effort != "none" && s.ModifiedAt != "" && len(s.Capabilities) > 0 && !slices.Contains(s.Capabilities, "thinking") {
			return doesNotThink
		}
		return ""
	}
	values := s.Thinking.Values
	var levels []string
	for _, v := range values {
		if name, ok := v.(string); ok {
			levels = append(levels, fmt.Sprintf("%q", name))
		}
	}
	canStop, canStart := slices.Contains(values, any(false)), slices.Contains(values, any(true))
	switch {
	case effort == "none" && canStop, effort != "none" && slices.Contains(values, any(effort)):
		return ""
	case !canStart && len(levels) == 0:
		return doesNotThink
	}

	// What igor sends; see the request methods of the two clients.
	sent := fmt.Sprintf("reasoning_effort %q", effort)
	if api == config.APIOllama {
		sent = fmt.Sprintf("think: %q", effort)
		if effort == "none" {
			sent = "think: false"
		}
	}

	var accepts, becomes string
	switch {
	case len(levels) > 0:
		accepts = "It accepts " + strings.Join(levels, ", ")
		if canStop {
			accepts += `, and "none" for no thinking.`
		} else {
			accepts += ", and its thinking cannot be turned off."
		}
	case canStop:
		accepts = `It has no levels: "none" turns its thinking off, and any other value cannot make it think less.`
	default:
		accepts = "Its thinking is always on and has no levels."
	}
	switch {
	case effort == "none":
		becomes = "takes that as " + thinkingName(values[0]) // the lowest
	case len(levels) == 0 && api != config.APIOllama:
		becomes = "takes that as thinking on"
	case strings.HasPrefix(strings.ReplaceAll(s.Details.Family, "-", ""), "gptoss"):
		// Older rules than for the other models.
		becomes = "refuses the request"
		if effort == "max" {
			becomes = `takes that as "high"`
		} else if api != config.APIOllama {
			switch effort {
			case "minimal":
				becomes = `takes that as "low"`
			case "xhigh", "ultra":
				becomes = `takes that as "high"`
			}
		}
	default:
		becomes = "uses the model's default instead: " + thinkingName(s.Thinking.Default)
	}
	return fmt.Sprintf("%s igor sends %s, and Ollama %s.", accepts, sent, becomes)
}

// valid reports whether the server described the controls in a way that igor
// knows, by the rules of Ollama itself.
func (s *shownModel) valid() bool {
	for _, v := range s.Thinking.Values {
		switch v.(type) {
		case bool, string:
		default:
			return false
		}
	}
	switch s.Thinking.Default.(type) {
	case bool, string:
		return slices.Contains(s.Thinking.Values, s.Thinking.Default)
	}
	return false
}

func thinkingName(value any) string {
	switch value {
	case true:
		return "thinking on"
	case false:
		return "thinking off"
	}
	return fmt.Sprintf("%q", value)
}
