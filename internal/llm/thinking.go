package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
)

// thinkingLimit is how long the server may take to say what a model accepts. It
// is long because looking up a name ending in .local can take five seconds by
// itself, and reading about a large model from a disk takes time too.
const thinkingLimit = 10 * time.Second

// ThinkingWarning says what is wrong with the reasoning_effort of the profile in
// use, or "" if nothing is. The error says why igor could not find out; there is
// none if there was nothing to find out. It asks the server, with one request and
// only if a reasoning_effort is set, so it can take up to thinkingLimit. The
// model is not loaded for it.
//
// Only Ollama says what a model accepts. On any other server there is nothing
// to find out.
func ThinkingWarning(ctx context.Context, cfg config.Config) (string, error) {
	m := cfg.Model
	if m.ReasoningEffort == "" {
		return "", nil
	}
	if m.API != config.APIOllama {
		if !strings.HasSuffix(strings.TrimRight(m.BaseURL, "/"), "/v1") {
			return "", nil // Ollama's address does
		}
		if _, other := m.ExtraBody["reasoning"]; other {
			return "", nil // Ollama goes by the effort in there
		}
	}
	ctx, cancel := context.WithTimeout(ctx, thinkingLimit)
	defer cancel()
	data, resp, err := post(ctx, nil, ollamaRoot(m.BaseURL)+"/api/show", os.Getenv(m.APIKeyEnv), map[string]string{"model": m.Name})
	if errors.Is(err, context.DeadlineExceeded) {
		return "", errors.New("the server took too long to say what the model accepts")
	}
	if err != nil {
		return "", err
	}
	// Whether this is Ollama is certain with its own API. Otherwise the answer
	// shows it: these are fields that servers imitating it leave out.
	var fields map[string]json.RawMessage
	notObject := json.Unmarshal(data, &fields)
	if m.API != config.APIOllama && (!succeeded(resp.StatusCode) || fields["thinking"] == nil && fields["modified_at"] == nil) {
		return "", nil
	}
	if !succeeded(resp.StatusCode) {
		return "", statusError(resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if notObject != nil {
		return "", fmt.Errorf("igor does not understand the server's answer to /api/show: %w", notObject)
	}
	var shown shownModel
	if err := json.Unmarshal(data, &shown); err != nil {
		return "", fmt.Errorf("igor does not understand the server's answer to /api/show: %w", err)
	}
	problem, err := shown.problem(m.API, m.ReasoningEffort)
	if problem == "" {
		return "", err
	}
	which := ""
	if cfg.Profile != "" {
		which = "profile " + cfg.Profile + ": "
	}
	return fmt.Sprintf("%sreasoning_effort %q does not suit the model %q. %s", which, m.ReasoningEffort, m.Name, problem), nil
}

// ThinkingWarnings calls found with what ThinkingWarning returns for each
// profile, if that is anything, or for the only model if there are no profiles. The servers are asked at the
// same time, found is called for one profile at a time, and all is done when it
// returns.
func ThinkingWarnings(ctx context.Context, cfg config.Config, found func(profile, warning string, err error)) {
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
			if warning, err := ThinkingWarning(ctx, cfg); warning != "" || err != nil {
				one.Lock()
				defer one.Unlock()
				found(cfg.Profile, warning, err)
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
func (s *shownModel) problem(api, effort string) (string, error) {
	if s.Thinking != nil && !s.valid() {
		raw, _ := json.Marshal(s.Thinking)
		return "", fmt.Errorf("igor does not understand what the server says about thinking: %.300s", raw)
	}
	if s.Thinking == nil {
		if effort != "none" && s.ModifiedAt != "" && len(s.Capabilities) > 0 && !slices.Contains(s.Capabilities, "thinking") {
			return doesNotThink, nil
		}
		if effort == "none" && !slices.Contains(s.Capabilities, "thinking") {
			return "", nil
		}
		return "", errors.New("the server does not say which values the model accepts; Ollama can since version 0.35.0, for most models")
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
		return "", nil
	case !canStart && len(levels) == 0:
		return doesNotThink, nil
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
	return fmt.Sprintf("%s igor sends %s, and Ollama %s.", accepts, sent, becomes), nil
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
