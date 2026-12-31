package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A destination is a place that notifications can be sent to: a notification plugin
// and the details it needs to find that place, such as the id of a channel. Work names
// a destination, never the details. Only the user defines one, so a model can choose
// among them and cannot send to a place of its own.

// Destination is one of them.
type Destination struct {
	Name string
	// Plugin is the notification plugin that sends to it.
	Plugin string
	// Description says what it is, for the user and the model.
	Description string
	// Fields are the details, in the order in which the config has them. The model is
	// not told what they are.
	Fields []Field
}

// Field is one detail. The value is a string, a bool or a json.Number, which keeps an id
// written as a number exact.
type Field struct {
	Name  string
	Value any
}

// Destinations are those that the config defines, in its order.
type Destinations []Destination

const (
	maxDestinationText   = 200  // characters of a description
	maxDestinationFields = 4000 // bytes of the names and values of the fields together
)

var (
	destinationNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,39}$`)
	fieldNameRE       = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_-]{0,63}$`)
)

// Find returns the destination with a name.
func (d Destinations) Find(name string) (Destination, bool) {
	i := slices.IndexFunc(d, func(one Destination) bool { return one.Name == name })
	if i < 0 {
		return Destination{}, false
	}
	return d[i], true
}

// PluginOf returns the plugin that sends to what work names: that of a destination, or
// else the name itself, which then is that of a plugin.
func (d Destinations) PluginOf(name string) string {
	if one, ok := d.Find(name); ok {
		return one.Plugin
	}
	return name
}

// To is the fields as a map, for the plugin. It is never nil.
func (d Destination) To() map[string]any {
	to := make(map[string]any, len(d.Fields))
	for _, f := range d.Fields {
		to[f.Name] = f.Value
	}
	return to
}

// Details is the fields in a line, for the user, or "" if there are none.
func (d Destination) Details() string {
	parts := make([]string, len(d.Fields))
	for i, f := range d.Fields {
		value := fmt.Sprint(f.Value)
		if text, ok := f.Value.(string); ok {
			value = quoteJSON(text)
		}
		parts[i] = f.Name + " " + value
	}
	return strings.Join(parts, ", ")
}

// UnmarshalJSON reads an object of names and destinations. A map would lose the order,
// and one of two with the same name.
func (d *Destinations) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil
	}
	members, err := membersOf(data)
	if err != nil {
		return errors.New(`destinations has to be an object of names and destinations, such as {"ops": {"plugin": "discord_notify", "channel": "1234567890"}}`)
	}
	*d = nil
	for _, m := range members {
		if _, twice := d.Find(m.name); twice {
			return fmt.Errorf("destinations has %q twice", m.name)
		}
		one, err := readDestination(m.name, data[m.value:m.end])
		if err != nil {
			return fmt.Errorf("destinations: %q: %w", m.name, err)
		}
		*d = append(*d, one)
	}
	return nil
}

func readDestination(name string, data []byte) (Destination, error) {
	d := Destination{Name: name}
	members, err := membersOf(data)
	if err != nil {
		return d, errors.New(`it has to be an object with a "plugin", such as {"plugin": "discord_notify", "channel": "1234567890"}`)
	}
	seen, size := map[string]bool{}, 0
	for _, m := range members {
		if seen[m.name] {
			return d, fmt.Errorf("it has %q twice", m.name)
		}
		seen[m.name] = true
		raw := data[m.value:m.end]
		switch m.name {
		case "plugin", "description":
			into := &d.Plugin
			if m.name == "description" {
				into = &d.Description
			}
			if raw[0] != '"' || json.Unmarshal(raw, into) != nil {
				return d, fmt.Errorf("%q has to be text in quotes", m.name)
			}
			continue
		}
		if lower := strings.ToLower(m.name); lower == "plugin" || lower == "description" {
			return d, fmt.Errorf("write %q in small letters, not %q", lower, m.name)
		}
		if !fieldNameRE.MatchString(m.name) {
			return d, fmt.Errorf("%q cannot be the name of a field: use letters, digits, - and _, beginning with a letter", m.name)
		}
		value, err := readField(raw)
		if err != nil {
			return d, fmt.Errorf("the field %q %w", m.name, err)
		}
		size += len(m.name) + len(raw)
		d.Fields = append(d.Fields, Field{m.name, value})
	}
	if size > maxDestinationFields {
		return d, fmt.Errorf("its fields take %d bytes together, and the most is %d", size, maxDestinationFields)
	}
	return d, nil
}

func readField(raw []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	switch v := value.(type) {
	case string, bool:
		return v, nil
	case json.Number:
		// A script would get another number than this, and send to somebody else.
		whole := !strings.ContainsAny(v.String(), ".eE")
		if _, err := strconv.Atoi(v.String()); whole && err != nil {
			return nil, errors.New("is a number with too many digits: put it in quotes")
		}
		if f, err := v.Float64(); err != nil || math.IsInf(f, 0) {
			return nil, errors.New("is a number that is too large: put it in quotes")
		}
		return v, nil
	}
	return nil, errors.New("has to be text, a number, true or false, and not a list, an object or null")
}

func (c *Config) checkDestinations() error {
	for _, d := range c.Destinations {
		wrong := func(format string, args ...any) error {
			return fmt.Errorf("destinations: %q: "+format, append([]any{d.Name}, args...)...)
		}
		_, builtin := builtinTools[d.Name]
		switch {
		case d.Name == NoNotify || d.Name == DefaultNotify:
			return wrong("a destination cannot have this name, which means something else where one is named")
		case builtin || slices.Contains(hostTools, d.Name):
			return wrong("a destination cannot have the name of a tool of igor's")
		case !destinationNameRE.MatchString(d.Name):
			return wrong("this cannot be the name of a destination: use small letters, digits, - and _, 40 at most, beginning with a letter or a digit")
		case d.Plugin == "":
			return wrong(`it needs a "plugin", the notification plugin that sends to it`)
		case !toolNameRE.MatchString(d.Plugin):
			return wrong(`"plugin" must be the name of a notification plugin, got %q`, d.Plugin)
		case d.Plugin == d.Name:
			return wrong("a destination cannot have the name of a plugin, here its own")
		case len([]rune(d.Description)) > maxDestinationText:
			return wrong("the description is longer than %d characters", maxDestinationText)
		}
		if _, is := c.Destinations.Find(d.Plugin); is {
			return wrong(`"plugin" is %q, which is another destination and not a plugin`, d.Plugin)
		}
	}
	return nil
}
