package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAskGroundedCitationsAndSuggestions(t *testing.T) {
	t.Parallel()
	nodeID := "11111111-1111-4111-8111-111111111111"
	bogus := "22222222-2222-4222-8222-222222222222"
	var gotAuth, gotModel, gotPrompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		var req struct {
			Model    string `json:"model"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		gotModel = req.Model
		gotPrompt = req.Messages[0].Content + req.Messages[1].Content
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{
				"message": map[string]any{
					"content": "Antwort mit Quelle [node:" + nodeID + "] und Unsinn [node:" + bogus + "].\nSUGGEST: parent=" + nodeID + "|title=Neu|subtitle=Idee|kind=2|reason=Test",
				},
			}},
		})
	}))
	defer srv.Close()
	c, err := New(Config{URL: srv.URL, Token: "tok", Model: "m1"})
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	var done Chunk
	nodes := []ContextNode{{ID: nodeID, Title: "Quelle", Kind: 2, Text: "Inhalt"}}
	err = c.Ask(context.Background(), "Start", "Was steht da?", nodes, func(ch Chunk) error {
		if ch.Done {
			done = ch
			return nil
		}
		text.WriteString(ch.Delta)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer tok" || gotModel != "m1" || !strings.Contains(gotPrompt, "Quelle") || !strings.Contains(gotPrompt, "Was steht da?") {
		t.Fatalf("request wrong: auth=%q model=%q prompt=%q", gotAuth, gotModel, gotPrompt)
	}
	if !strings.Contains(text.String(), "Antwort mit Quelle") || strings.Contains(text.String(), "SUGGEST:") {
		t.Fatalf("stream text = %q", text.String())
	}
	if len(done.Citations) != 1 || done.Citations[0].NodeID != nodeID {
		t.Fatalf("citations = %+v", done.Citations)
	}
	if len(done.Suggestions) != 1 || done.Suggestions[0].Title != "Neu" || done.Suggestions[0].ParentID != nodeID {
		t.Fatalf("suggestions = %+v", done.Suggestions)
	}
}

func TestAskUpstreamError(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	c, _ := New(Config{URL: srv.URL})
	if err := c.Ask(context.Background(), "s", "q", nil, func(Chunk) error { return nil }); err == nil {
		t.Fatal("expected error")
	}
}
