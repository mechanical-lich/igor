package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// Profile is a named model with the settings that suit it. It holds only what
// differs from the shared settings in the rest of the config; see UseProfile.
type Profile struct {
	// Description says what the model is good and bad at, to choose by.
	Description string `json:"description"`
	// Model, Limits and PluginMode replace the settings of the same names. A
	// null puts one back to its default. Limits may hold only profileLimits:
	// choosing another model must not change what plugins may do.
	Model      map[string]json.RawMessage `json:"model"`
	Limits     map[string]json.RawMessage `json:"limits"`
	PluginMode *string                    `json:"plugin_mode"`
	// WritePlugins is false for a model that is no good at writing plugins. It
	// may then not change anything in the plugins folder.
	WritePlugins *bool `json:"write_plugins"`
}

// profileLimits are the limits that depend on the model.
var profileLimits = []string{"max_steps", "max_tool_output"}

var profileNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ProfileNames returns the names of the profiles there are, sorted.
func (c *Config) ProfileNames() []string { return slices.Sorted(maps.Keys(c.Profiles)) }

// Description is that of the profile in use.
func (c *Config) Description() string { return c.Profiles[c.Profile].Description }

// UseProfile returns the config with the settings of another profile. It is for the
// same role as before.
func (c *Config) UseProfile(name string) (Config, error) {
	if c.shared == nil {
		return Config{}, errors.New("the config has no profiles")
	}
	if _, ok := c.Profiles[name]; !ok {
		return Config{}, fmt.Errorf("there is no profile %q in the config; there are: %s", name, strings.Join(c.ProfileNames(), ", "))
	}
	out, err := c.shared.with(name)
	if err != nil {
		return Config{}, fmt.Errorf("profile %q: %w", name, err)
	}
	if c.Role != "" {
		return out.UseRole(c.Role)
	}
	return out, nil
}

// chooseProfile applies the profile asked for, or else the one the file names.
// It checks all of them, so that a mistake in one shows before it is needed.
func (c *Config) chooseProfile(asked string, modelNamed bool) error {
	if len(c.Profiles) == 0 {
		if asked != "" || c.Profile != "" {
			return errors.New("the config names a profile, or one was asked for, but there are none; add it under profiles")
		}
		return c.checkModel()
	}
	if asked != "" {
		c.Profile = asked
	}
	if c.Profile == "" {
		return fmt.Errorf("the config has profiles but does not say which to use; set profile, or start with -profile, giving one of: %s", strings.Join(c.ProfileNames(), ", "))
	}
	for _, name := range c.ProfileNames() {
		if !profileNameRE.MatchString(name) {
			return fmt.Errorf("profile %q: a name may only use letters, digits, dots, _ and -, and must begin with a letter or digit", name)
		}
		if _, named := c.Profiles[name].Model["name"]; !named && !modelNamed {
			return fmt.Errorf("profile %q does not say which model to use: set its model.name", name)
		}
	}
	shared := *c
	c.shared = &shared
	for _, name := range c.ProfileNames() {
		if _, err := c.UseProfile(name); err != nil {
			return err
		}
	}
	chosen, err := c.UseProfile(c.Profile)
	if err != nil {
		return err
	}
	*c = chosen
	return nil
}

// with returns the shared settings, which c holds, with a profile's on top.
func (c *Config) with(name string) (Config, error) {
	p, out := c.Profiles[name], *c
	out.Profile, out.shared = name, c

	own := maps.Clone(p.Model)
	if own == nil {
		own = map[string]json.RawMessage{}
	}
	for _, key := range []string{"api", "base_url", "name"} {
		if isNull(own[key]) {
			return out, fmt.Errorf("model.%s cannot be null", key)
		}
	}
	// One server's key must not be sent to another.
	if _, moved := own["base_url"]; moved {
		if _, given := own["api_key_env"]; !given {
			own["api_key_env"] = json.RawMessage(`""`)
		}
	}
	if isNull(own["api_key_env"]) {
		own["api_key_env"] = json.RawMessage(`""`)
	}
	var model Model
	if err := overlay(&model, c.Model, Default().Model, own, nil); err != nil {
		return out, fmt.Errorf("model.%w", err)
	}
	// Inherited settings that the profile's API has no use for are dropped. Any
	// that the profile sets itself are left, to be reported.
	if model.API != c.Model.API {
		inherited := func(key string) bool { _, set := own[key]; return !set }
		if model.API != APIOllama {
			if inherited("draft_num_predict") {
				model.DraftNumPredict = nil
			}
			if inherited("num_batch") {
				model.NumBatch = nil
			}
			if inherited("keep_alive") {
				model.KeepAlive = ""
			}
		}
		if model.API != APIOpenAI && inherited("extra_body") {
			model.ExtraBody = nil
		}
	}
	out.Model = model

	var limits Limits
	if err := overlay(&limits, c.Limits, Default().Limits, p.Limits, profileLimits); err != nil {
		return out, fmt.Errorf("limits.%w", err)
	}
	if limits.MaxSteps < 1 && p.Limits["max_steps"] != nil {
		return out, fmt.Errorf("limits.max_steps must be at least 1, got %d", limits.MaxSteps)
	}
	out.Limits = limits
	if p.PluginMode != nil {
		out.PluginMode = *p.PluginMode
	}
	out.WritePlugins = p.WritePlugins == nil || *p.WritePlugins

	if err := out.checkModel(); err != nil {
		return out, err
	}
	return out, out.checkTools()
}

func isNull(raw json.RawMessage) bool { return raw != nil && string(bytes.TrimSpace(raw)) == "null" }

// overlay fills in out from shared, with the settings in own in place of the
// shared ones. Null stands for the default. Only the names in allowed may be
// used, or any there is if it is nil. Names have to be exact: the JSON decoder
// would take "Base_URL" for base_url, and the rules about that setting would
// then not see it.
func overlay[T any](out *T, shared, defaults T, own map[string]json.RawMessage, allowed []string) error {
	fields := func(v T) (map[string]json.RawMessage, error) {
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		var m map[string]json.RawMessage
		return m, json.Unmarshal(raw, &m)
	}
	merged, err := fields(shared)
	if err != nil {
		return err
	}
	normal, err := fields(defaults)
	if err != nil {
		return err
	}
	if allowed == nil {
		allowed = slices.Sorted(maps.Keys(normal))
	}
	for _, key := range slices.Sorted(maps.Keys(own)) {
		if !slices.Contains(allowed, key) {
			return fmt.Errorf("%s cannot be set in a profile; these can: %s", key, strings.Join(allowed, ", "))
		}
		merged[key] = own[key]
		if isNull(own[key]) {
			merged[key] = normal[key]
		}
		// One at a time, so that the error can name the setting.
		var try T
		if err := json.Unmarshal([]byte(`{"`+key+`":`+string(merged[key])+`}`), &try); err != nil {
			return fmt.Errorf("%s has a value of the wrong kind: %s", key, own[key])
		}
	}
	raw, err := json.Marshal(merged)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, out)
}

// Server is the address of the model server, safe to show.
func (m *Model) Server() string {
	if u, err := url.Parse(m.BaseURL); err == nil {
		return u.Redacted()
	}
	return m.BaseURL
}

// Using says which model is in use and where, for the start of a chat or log.
func (c *Config) Using() string {
	text := "model " + c.Model.Name + " at " + c.Model.Server()
	if c.Profile != "" {
		text = "profile " + c.Profile + ", " + text
	}
	return text
}
