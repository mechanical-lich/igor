package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/mechanical-lich/igor/internal/notes"
)

// UseNotes loads the user's saved notes into the system prompt and gives the
// model the two tools that change them. The descriptions tell the model to
// save a note only when the user asks: a note is read at the start of every
// later session, so a wrong one written on the model's own initiative would
// keep misleading it.
func (a *Agent) UseNotes(store *notes.Store) {
	a.AddToSystemPrompt(store.Prompt())

	a.AddTool("remember",
		"Save a short note that will be shown to you at the start of every future session. "+
			"Use this ONLY when the user explicitly asks you to remember, note or keep something for later. "+
			"Never save a note on your own initiative. Write the note so it makes sense on its own.",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"note": map[string]any{"type": "string", "description": fmt.Sprintf("The fact or instruction to remember, in one sentence (%d characters at most)", notes.MaxNote)},
			},
			"required": []string{"note"},
		},
		func(_ context.Context, args string) (string, error) {
			note, err := stringArg(args, "note")
			if err != nil {
				return "", err
			}
			if err := store.Add(note); err != nil {
				return "", err
			}
			return "Saved. This note will be available in future sessions.", nil
		})

	a.AddTool("forget",
		"Delete one saved note. Use this ONLY when the user asks you to forget or remove something you were told to remember.",
		map[string]any{
			"type": "object",
			"properties": map[string]any{
				"text": map[string]any{"type": "string", "description": "Words that appear in the note to delete, enough to match only that note"},
			},
			"required": []string{"text"},
		},
		func(_ context.Context, args string) (string, error) {
			text, err := stringArg(args, "text")
			if err != nil {
				return "", err
			}
			removed, err := store.Remove(text)
			if err != nil {
				return "", err
			}
			return "Forgotten: " + removed, nil
		})
}

// stringArg reads one required string from a tool call's JSON arguments.
func stringArg(args, name string) (string, error) {
	var parsed map[string]any
	if strings.TrimSpace(args) != "" {
		if err := json.Unmarshal([]byte(args), &parsed); err != nil {
			return "", fmt.Errorf("arguments are not a JSON object: %v", err)
		}
	}
	value, ok := parsed[name].(string)
	if !ok || strings.TrimSpace(value) == "" {
		return "", errors.New(`missing required argument "` + name + `"`)
	}
	return value, nil
}
