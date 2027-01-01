package tui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestThinkingWarningOnTheScreen(t *testing.T) {
	answer := make(chan struct{})
	ollama := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-answer
		io.WriteString(w, `{"thinking":{"values":[false,true],"default":true}}`)
	}))
	defer ollama.Close()
	// The screen is there, and answers, before the server has said anything.
	s := startWith(t, `"model": {"api": "ollama", "base_url": "`+ollama.URL+`", "name": "m", "reasoning_effort": "low"}`, nil, "Hello there")
	s.write("hi")
	s.press("enter")
	s.shows("Hello there")
	s.lacks("Warning")
	close(answer)
	s.shows("Warning: reasoning_effort")
}
