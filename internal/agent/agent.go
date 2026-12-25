// Package agent talks to an OpenAI-compatible chat-completions endpoint.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

type Config struct {
	URL   string
	Token string
	Model string
}

type ContextNode struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	Kind     int    `json:"kind"`
	Text     string `json:"text,omitempty"`
}

type Citation struct {
	NodeID string `json:"node_id"`
	Title  string `json:"title"`
}

type Suggestion struct {
	ParentID string `json:"parent_id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle,omitempty"`
	Kind     int    `json:"kind"`
	Reason   string `json:"reason,omitempty"`
}

type Chunk struct {
	Delta       string       `json:"delta,omitempty"`
	Done        bool         `json:"done,omitempty"`
	Citations   []Citation   `json:"citations,omitempty"`
	Suggestions []Suggestion `json:"suggestions,omitempty"`
}

type Client struct {
	cfg  Config
	http *http.Client
}

func New(cfg Config) (*Client, error) {
	if cfg.URL == "" {
		return nil, errors.New("agent URL not configured")
	}
	if cfg.Model == "" {
		cfg.Model = "latest"
	}
	return &Client{cfg: cfg, http: &http.Client{Timeout: 120 * time.Second}}, nil
}

func (c *Client) Configured() bool { return c != nil && c.cfg.URL != "" }
func (c *Client) Model() string    { return c.cfg.Model }

func (c *Client) Ask(ctx context.Context, spaceName, question string, nodes []ContextNode, emit func(Chunk) error) error {
	if c == nil || c.cfg.URL == "" {
		return errors.New("agent not configured")
	}
	var sb strings.Builder
	sb.WriteString("Du bist ATLAS, der Crew-Agent im Mindspace. Antworte auf Deutsch, kurz und faktenbasiert.\n")
	sb.WriteString("Nutze ausschließlich die folgenden Knoten als Quellen. Zitiere verwendete Quellen mit [node:ID].\n")
	sb.WriteString("Erfinde niemals IDs. Wenn du eine neue Knotenidee vorschlägst, hänge optional eine Zeile an: ")
	sb.WriteString("SUGGEST: parent=<ID oder leer für Wurzel>|title=<Titel>|subtitle=<Untertitel>|kind=<0-4>|reason=<Grund>\n")
	if spaceName != "" {
		sb.WriteString("Mindspace: " + spaceName + "\n")
	}
	sb.WriteString("Knoten:\n")
	for _, n := range nodes {
		fmt.Fprintf(&sb, "- [node:%s] (%d) %s", n.ID, n.Kind, n.Title)
		if n.Subtitle != "" {
			sb.WriteString(" — " + n.Subtitle)
		}
		if n.Text != "" {
			r := []rune(n.Text)
			text := n.Text
			if len(r) > 600 {
				text = string(r[:600]) + "…"
			}
			sb.WriteString(" :: " + strings.ReplaceAll(text, "\n", " "))
		}
		sb.WriteString("\n")
	}
	reqBody := map[string]any{
		"model": c.cfg.Model,
		"messages": []map[string]string{
			{"role": "system", "content": sb.String()},
			{"role": "user", "content": question},
		},
		"temperature": 0.2,
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return err
	}
	endpoint := strings.TrimRight(c.cfg.URL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.cfg.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.cfg.Token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("agent upstream status %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return fmt.Errorf("decode agent response: %w", err)
	}
	if len(parsed.Choices) == 0 {
		return errors.New("agent returned no choices")
	}
	answer := strings.TrimSpace(parsed.Choices[0].Message.Content)
	cites, suggestions, clean := extract(answer, nodes)
	for _, piece := range splitChunks(clean, 120) {
		if err := emit(Chunk{Delta: piece}); err != nil {
			return err
		}
	}
	return emit(Chunk{Done: true, Citations: cites, Suggestions: suggestions})
}

var citeRe = regexp.MustCompile(`\[node:([0-9a-fA-F-]{36})\]`)

func extract(answer string, nodes []ContextNode) ([]Citation, []Suggestion, string) {
	byID := map[string]ContextNode{}
	for _, n := range nodes {
		byID[n.ID] = n
	}
	seen := map[string]bool{}
	var cites []Citation
	for _, m := range citeRe.FindAllStringSubmatch(answer, -1) {
		id := strings.ToLower(m[1])
		if seen[id] {
			continue
		}
		if n, ok := byID[id]; ok {
			seen[id] = true
			cites = append(cites, Citation{NodeID: id, Title: n.Title})
		}
	}
	var suggestions []Suggestion
	var keptLines []string
	for _, line := range strings.Split(answer, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "SUGGEST:") {
			if s, ok := parseSuggestion(strings.TrimSpace(strings.TrimPrefix(trimmed, "SUGGEST:")), byID); ok {
				suggestions = append(suggestions, s)
			}
			continue
		}
		keptLines = append(keptLines, line)
	}
	clean := strings.TrimSpace(strings.Join(keptLines, "\n"))
	for i := range cites {
		// citations resolve to real nodes only
		_ = i
	}
	return cites, suggestions, clean
}

func parseSuggestion(v string, byID map[string]ContextNode) (Suggestion, bool) {
	var s Suggestion
	for _, part := range strings.Split(v, "|") {
		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}
		k := strings.TrimSpace(kv[0])
		val := strings.TrimSpace(kv[1])
		switch k {
		case "parent":
			if val != "" {
				if _, ok := byID[val]; !ok {
					return s, false
				}
				s.ParentID = val
			}
		case "title":
			s.Title = val
		case "subtitle":
			s.Subtitle = val
		case "kind":
			fmt.Sscanf(val, "%d", &s.Kind)
		case "reason":
			s.Reason = val
		}
	}
	if s.Title == "" || utf8.RuneCountInString(s.Title) > 256 {
		return s, false
	}
	if s.Kind < 0 || s.Kind > 4 {
		return s, false
	}
	if utf8.RuneCountInString(s.Subtitle) > 1024 {
		s.Subtitle = string([]rune(s.Subtitle)[:1024])
	}
	return s, true
}

func splitChunks(s string, maxRunes int) []string {
	if s == "" {
		return nil
	}
	var out []string
	runes := []rune(s)
	for len(runes) > 0 {
		n := maxRunes
		if len(runes) < n {
			n = len(runes)
		}
		out = append(out, string(runes[:n]))
		runes = runes[n:]
	}
	return out
}
