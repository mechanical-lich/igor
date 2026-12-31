package app

import (
	"encoding/json"
	"path"
	"regexp"
	"strings"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
)

// StepNames puts tool calls into words, such as "Writing plugin haiku_writer".
// It follows a chat from its start, because the same call means something else
// the second time: writing a plugin again is changing it, or fixing it. The zero
// value is ready to use.
type StepNames struct {
	known  map[string]bool   // plugin files that are known to exist
	broken map[string]bool   // those that failed this turn and were not written since
	files  map[string]string // the file of a tool whose name differs from it
}

// NewTurn is to be called for each message from the user.
func (s *StepNames) NewTurn() { s.broken = nil }

// Name says what a tool call does. If the arguments cannot be understood it is
// only the name of the tool.
func (s *StepNames) Name(tool, args string) string {
	if tool == agent.RunPluginTool {
		inner, innerArgs, err := agent.UnwrapRunPlugin(args)
		if err != nil {
			return tool
		}
		return s.Name(inner, innerArgs)
	}
	given := map[string]any{}
	if strings.TrimSpace(args) != "" && json.Unmarshal([]byte(args), &given) != nil {
		return tool
	}
	// with adds one of the arguments to what is done.
	with := func(doing, name string) string {
		if value := argument(given, name); value != "" {
			return doing + " " + value
		}
		return tool
	}

	switch tool {
	case "write_file":
		file := cleanPath(argument(given, "path"))
		if name, ok := libraryName(file); ok {
			return "Writing shared code " + name
		}
		if name, ok := strings.CutSuffix(path.Base(file), ".json"); ok && plugin.IsManifest(file) {
			return "Writing the manifest of library " + name
		}
		name, ok := pluginName(file)
		switch {
		case file == "":
			return tool
		case !ok:
			return "Writing file " + file
		case s.broken[name]:
			return "Fixing plugin " + name
		case s.known[name]:
			return "Changing plugin " + name
		}
		return "Writing plugin " + name
	case "delete_file":
		if name, ok := pluginName(cleanPath(argument(given, "path"))); ok {
			return "Deleting plugin " + name
		}
		return with("Deleting", "path")
	case "read_file":
		return with("Reading", "path")
	case "query_csv":
		return with("Querying", "path")
	case "list_files":
		if argument(given, "path") == "" {
			return "Listing files"
		}
		return with("Listing files in", "path")
	case "http_get":
		return with("Fetching", "url")
	case "mermaid_to_svg":
		return "Drawing a diagram"
	case "svg_to_png":
		return "Converting a picture to PNG"
	case "export_csv", "export_json":
		return with("Writing file", "path")
	case "schedule_plugin":
		return with("Scheduling", "plugin")
	case "schedule_prompt":
		return with("Scheduling prompt", "title")
	case "start_background_task":
		return with("Queuing background task", "title")
	case "list_tasks":
		return "Listing tasks and schedules"
	case "task_status":
		return with("Checking", "id")
	case "cancel_task":
		return with("Cancelling", "id")
	case "resume_schedule":
		return with("Resuming schedule", "id")
	case "whats_new":
		return "Checking what is new"
	case agent.DescribePluginTool:
		return with("Looking up plugin", "name")
	case agent.DescribeLibraryTool:
		return with("Looking up library", "name")
	case agent.SearchPluginsTool:
		return with("Searching for plugins to install:", "query")
	case agent.InstallPluginTool:
		return with("Proposing to install", "name")
	case config.RunCommandTool:
		return with("Running command", "name")
	case "remember":
		return "Saving a note"
	case "forget":
		return "Deleting a note"
	}
	return "Running " + tool
}

// Preparing is Name for a call that the model is still writing, going by the
// arguments that are complete.
func (s *StepNames) Preparing(tool, args string) string { return s.Name(tool, completeMembers(args)) }

// Finished takes note of how a tool call went.
func (s *StepNames) Finished(tool, args, result string, failed bool) {
	if tool == agent.RunPluginTool {
		inner, innerArgs, err := agent.UnwrapRunPlugin(args)
		if err == nil {
			s.Finished(inner, innerArgs, result, failed)
		}
		return
	}
	if s.known == nil {
		s.known, s.files = map[string]bool{}, map[string]string{}
	}
	if s.broken == nil {
		s.broken = map[string]bool{}
	}
	var given map[string]any
	json.Unmarshal([]byte(args), &given)
	name, isPlugin := pluginName(cleanPath(argument(given, "path")))

	switch tool {
	case "write_file":
		if isPlugin && !failed {
			s.known[name] = true
			delete(s.broken, name)
			if loaded := newTools(result); len(loaded) == 1 {
				s.files[loaded[0]] = name
			}
		}
	case "read_file":
		if isPlugin && !failed {
			s.known[name] = true
		}
	case "delete_file":
		if isPlugin && !failed {
			delete(s.known, name)
			delete(s.broken, name)
		}
	default:
		file := tool
		if name, ok := s.files[tool]; ok {
			file = name
		}
		if failed {
			s.broken[file] = true
		} else {
			s.known[file] = true
			delete(s.broken, file)
		}
	}
	for _, name := range loadFailures(result) {
		s.known[name], s.broken[name] = true, true
	}
}

// Replay follows a saved conversation and returns the names of all its tool
// calls, in order.
func (s *StepNames) Replay(messages []llm.Message) []string {
	var names []string
	type waiting struct {
		at   int
		call llm.FunctionCall
	}
	calls := map[string]waiting{} // by id, those without a result yet
	for _, m := range messages {
		switch m.Role {
		case llm.RoleUser:
			s.NewTurn()
		case llm.RoleAssistant:
			for _, call := range m.ToolCalls {
				calls[call.ID] = waiting{len(names), call.Function}
				names = append(names, s.Name(call.Function.Name, call.Function.Arguments))
			}
		case llm.RoleTool:
			if w, ok := calls[m.ToolCallID]; ok {
				// Named again, now that the calls before it have finished.
				names[w.at] = s.Name(w.call.Name, w.call.Arguments)
				s.Finished(w.call.Name, w.call.Arguments, m.Content, saysFailed(m.Content))
				delete(calls, m.ToolCallID)
			}
		}
	}
	return names
}

func argument(given map[string]any, name string) string {
	value, _ := given[name].(string)
	return strings.Join(strings.Fields(value), " ")
}

// cleanPath writes a workspace path the one way, so that "/plugins/a.bas" and
// "./plugins/a.bas" are the same file.
func cleanPath(p string) string {
	if p == "" {
		return ""
	}
	return strings.TrimPrefix(path.Clean("/"+p), "/")
}

func pluginName(file string) (string, bool) { return scriptIn(plugin.Dir, file) }

func libraryName(file string) (string, bool) { return scriptIn(plugin.LibDir, file) }

func scriptIn(dir, file string) (string, bool) {
	folder, base := path.Split(file)
	name, ok := strings.CutSuffix(base, ".bas")
	return name, ok && name != "" && folder == dir+"/"
}

// completeMembers cuts JSON that is still being written down to an object with
// the members that are complete.
func completeMembers(partial string) string {
	members := map[string]json.RawMessage{}
	dec := json.NewDecoder(strings.NewReader(partial))
	if start, err := dec.Token(); err == nil && start == json.Delim('{') {
		for dec.More() {
			name, err := dec.Token()
			if err != nil {
				break
			}
			var value json.RawMessage
			if dec.Decode(&value) != nil {
				break
			}
			if name, ok := name.(string); ok {
				members[name] = value
			}
		}
	}
	whole, _ := json.Marshal(members)
	return string(whole)
}

var (
	failureRE = regexp.MustCompile(`(?m)^- ` + plugin.Dir + `/([^/\n]+)\.bas: `)
	newToolRE = regexp.MustCompile(`(?m)^- (\S+) \(arguments: `)
)

// section returns the part of a tool's result under one of the headings that
// the agent adds to it.
func section(result, heading string) string {
	_, after, _ := strings.Cut(result, heading)
	for _, next := range []string{agent.LoadFailureHeader, agent.NewToolHeader, agent.WarningHeader, agent.RemovedHeader} {
		after, _, _ = strings.Cut(after, next)
	}
	return after
}

func loadFailures(result string) []string {
	return firstGroups(failureRE, section(result, agent.LoadFailureHeader))
}

func newTools(result string) []string {
	return firstGroups(newToolRE, section(result, agent.NewToolHeader))
}

func firstGroups(re *regexp.Regexp, text string) []string {
	var found []string
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		found = append(found, m[1])
	}
	return found
}

// saysFailed reports whether a saved result is that of a tool that failed. The
// file does not say, but the agent puts the error on a line of its own.
func saysFailed(result string) bool {
	return strings.HasPrefix(result, "error: ") || strings.Contains(result, "\nerror: ")
}
