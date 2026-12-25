package usage

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"
)

func (w Window) contains(t time.Time) bool {
	return !t.Before(w.Start) && t.Before(w.End)
}

func walkRecords(ctx context.Context, dir, suffix string, w Window, read func(fs.FS, string) error) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	files := root.FS()
	return fs.WalkDir(files, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(path, suffix) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.ModTime().Before(w.Start) {
			return nil
		}
		return read(files, path)
	})
}

type sessionUsage struct {
	requests, agents map[string]bool
	peakInput        int64
}

func (limits ClaudeLimits) claude(ctx context.Context, root string, w Window) (Source, error) {
	// Streaming writes multiple content blocks with the same message ID.
	// Keep the latest usage snapshot, including across copied transcripts.
	messages := make(map[string]assistant)
	err := walkRecords(ctx, root, ".jsonl", w, func(files fs.FS, path string) error {
		return readTranscript(ctx, files, path, w, messages)
	})
	if err != nil {
		return Source{}, err
	}
	g := groups{}
	sessions := make(map[string]*sessionUsage)
	agents := make(map[string]bool)
	requests := make(map[string]bool)
	for _, a := range messages {
		agents[a.AgentID] = true
		requests[a.RequestID] = true
		u := a.Message.Usage
		c := Counts{Events: 1, Input: u.Input + u.CacheRead + u.CacheWrite, CacheRead: u.CacheRead, Output: u.Output}
		if a.SessionID != "" {
			session := sessions[a.SessionID]
			if session == nil {
				session = &sessionUsage{requests: make(map[string]bool), agents: make(map[string]bool)}
				sessions[a.SessionID] = session
			}
			if limits.Requests > 0 && a.RequestID != "" {
				session.requests[a.RequestID] = true
			}
			if limits.Agents > 0 && a.AgentID != "" {
				session.agents[a.AgentID] = true
			}
			session.peakInput = max(session.peakInput, c.Input)
		}
		if a.AgentID != "" || a.Sidechain {
			c.SubagentEvents = 1
		}
		g.add(projectName(a.CWD), a.Message.Model, c)
	}
	delete(agents, "")
	delete(requests, "")
	s := g.source("claude", "assistant messages")
	s.Fanout = &Fanout{Sessions: len(sessions), Agents: len(agents), Requests: len(requests)}
	addBudget := func(metric string, limit int64, value func(*sessionUsage) int64) {
		if limit == 0 {
			return
		}
		b := Budget{Metric: metric, Limit: limit}
		for _, session := range sessions {
			n := value(session)
			b.Peak = max(b.Peak, n)
			if n > limit {
				b.Over++
			}
		}
		s.Fanout.Budgets = append(s.Fanout.Budgets, b)
	}
	addBudget("requests", limits.Requests, func(s *sessionUsage) int64 { return int64(len(s.requests)) })
	addBudget("agents", limits.Agents, func(s *sessionUsage) int64 { return int64(len(s.agents)) })
	addBudget("input_tokens_per_message", limits.Input, func(s *sessionUsage) int64 { return s.peakInput })
	return s, nil
}

type assistant struct {
	Type      string    `json:"type"`
	Timestamp time.Time `json:"timestamp"`
	CWD       string    `json:"cwd"`
	SessionID string    `json:"sessionId"`
	RequestID string    `json:"requestId"`
	AgentID   string    `json:"agentId"`
	Sidechain bool      `json:"isSidechain"`
	Message   struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input      int64 `json:"input_tokens"`
			CacheRead  int64 `json:"cache_read_input_tokens"`
			CacheWrite int64 `json:"cache_creation_input_tokens"`
			Output     int64 `json:"output_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

func readTranscript(ctx context.Context, files fs.FS, path string, w Window, messages map[string]assistant) error {
	f, err := files.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(nil, 64<<20)
	for line := 1; scanner.Scan(); line++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var a assistant
		if err := json.Unmarshal(scanner.Bytes(), &a); err != nil {
			return fmt.Errorf("%s:%d: invalid transcript record: %w", path, line, err)
		}
		m := a.Message
		if a.Type != "assistant" || m.Model == "<synthetic>" || m.Usage == nil || !w.contains(a.Timestamp) {
			continue
		}
		if m.ID == "" {
			return fmt.Errorf("%s:%d: assistant usage missing message ID", path, line)
		}
		if !a.Timestamp.Before(messages[m.ID].Timestamp) {
			messages[m.ID] = a
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	return nil
}

func paseo(ctx context.Context, root string, w Window) (Source, error) {
	g := groups{}
	err := walkRecords(ctx, root, ".json", w, func(files fs.FS, path string) error {
		b, err := fs.ReadFile(files, path)
		if err != nil {
			return err
		}
		var a struct {
			CreatedAt time.Time `json:"createdAt"`
			CWD       string    `json:"cwd"`
			Provider  string    `json:"provider"`
			Config    struct {
				Model string `json:"model"`
			} `json:"config"`
			Labels map[string]string `json:"labels"`
		}
		if err := json.Unmarshal(b, &a); err != nil {
			return fmt.Errorf("reading %s: %w", path, err)
		}
		if w.contains(a.CreatedAt) {
			c := Counts{Events: 1}
			if a.Labels["paseo.parent-agent-id"] != "" {
				c.SubagentEvents = 1
			}
			g.add(projectName(a.CWD), a.Provider+"/"+a.Config.Model, c)
		}
		return ctx.Err()
	})
	return g.source("paseo", "agent launches"), err
}
