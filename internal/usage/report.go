// Package usage reports independent observations of AI activity, not a bill.
package usage

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jeefy/convergence/internal/clientconfig"
)

type Window struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type Report struct {
	Window
	Sources []Source `json:"sources"`
	Skipped []string `json:"skipped,omitempty"`
}

type Source struct {
	Name   string  `json:"name"`
	Unit   string  `json:"unit"`
	Total  Counts  `json:"total"`
	Rows   []Row   `json:"rows"`
	Fanout *Fanout `json:"fanout,omitempty"`
}

type Fanout struct {
	Sessions int      `json:"session_ids"`
	Agents   int      `json:"agent_ids"`
	Requests int      `json:"request_ids"`
	Budgets  []Budget `json:"budgets,omitempty"`
}

type ClaudeLimits struct {
	Requests, Agents, Input int64
}

type Budget struct {
	Metric string `json:"metric"`
	Limit  int64  `json:"limit"`
	Peak   int64  `json:"peak"`
	Over   int    `json:"sessions_over"`
}

type Counts struct {
	Events         int64 `json:"events"`
	SubagentEvents int64 `json:"subagent_events"`
	Input          int64 `json:"input_tokens"`
	CacheRead      int64 `json:"cache_read_tokens"`
	Output         int64 `json:"output_tokens"`
}

type Row struct {
	Project string `json:"project_or_caller"`
	Model   string `json:"model"`
	Counts
}

type key struct{ project, model string }
type groups map[key]Counts

func (c *Counts) add(other Counts) {
	c.Events += other.Events
	c.SubagentEvents += other.SubagentEvents
	c.Input += other.Input
	c.CacheRead += other.CacheRead
	c.Output += other.Output
}

func label(s string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
	if s == "" {
		return "(unknown)"
	}
	return s
}

func (g groups) add(project, model string, counts Counts) {
	k := key{label(project), label(model)}
	c := g[k]
	c.add(counts)
	g[k] = c
}

func projectName(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Base(dir)
}

func (g groups) source(name, unit string) Source {
	s := Source{Name: name, Unit: unit, Rows: make([]Row, 0, len(g))}
	for k, counts := range g {
		s.Rows = append(s.Rows, Row{k.project, k.model, counts})
		s.Total.add(counts)
	}
	slices.SortFunc(s.Rows, func(a, b Row) int {
		return cmp.Or(cmp.Compare(b.Events, a.Events), cmp.Compare(a.Project, b.Project), cmp.Compare(a.Model, b.Model))
	})
	return s
}

func Collect(ctx context.Context, w Window, source, dsn string, limits ClaudeLimits) (Report, error) {
	r := Report{Window: w}
	if limits.Requests < 0 || limits.Agents < 0 || limits.Input < 0 {
		return r, errors.New("session budgets cannot be negative")
	}
	if limits != (ClaudeLimits{}) && source != "" && source != "claude" {
		return r, errors.New("session budgets require --source claude or all sources")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return r, err
	}
	local := []struct {
		name, path string
		read       func(context.Context, string, Window) (Source, error)
	}{
		{"claude", filepath.Join(cmp.Or(os.Getenv("CLAUDE_CONFIG_DIR"), filepath.Join(home, ".claude")), "projects"), limits.claude},
		{"copilot", filepath.Join(cmp.Or(os.Getenv("COPILOT_HOME"), filepath.Join(home, ".copilot")), "session-store.db"), sqlite("copilot", "usage events", copilotQuery)},
		{"opencode", filepath.Join(cmp.Or(os.Getenv("XDG_DATA_HOME"), filepath.Join(home, ".local", "share")), "opencode", "opencode.db"), sqlite("opencode", "assistant messages", openCodeQuery)},
		{"hermes", filepath.Join(clientconfig.HermesHome(home), "state.db"), sqlite("hermes", "session API calls", hermesQuery)},
		{"paseo", filepath.Join(clientconfig.PaseoHome(home), "agents"), paseo},
	}
	for _, src := range local {
		if source != "" && source != src.name {
			continue
		}
		if _, err := os.Stat(src.path); err != nil {
			required := src.name == "claude" && limits != (ClaudeLimits{})
			if source == "" && !required && errors.Is(err, os.ErrNotExist) {
				r.Skipped = append(r.Skipped, src.name)
				continue
			}
			return r, fmt.Errorf("%s: %w", src.name, err)
		}
		result, err := src.read(ctx, src.path, w)
		if err != nil {
			return r, fmt.Errorf("%s: %w", src.name, err)
		}
		r.Sources = append(r.Sources, result)
	}
	if source == "gateway" || (source == "" && dsn != "") {
		if dsn == "" {
			return r, errors.New("gateway requires CONVERGENCE_USAGE_DSN or --db-dsn")
		}
		g, err := gateway(ctx, dsn, w)
		if err != nil {
			return r, fmt.Errorf("gateway: %w", err)
		}
		r.Sources = append(r.Sources, g.source("gateway", "inference requests"))
	} else if source == "" {
		r.Skipped = append(r.Skipped, "gateway")
	}
	if len(r.Sources) == 0 {
		if source != "" {
			return r, fmt.Errorf("unknown usage source %q", source)
		}
		return r, errors.New("no local usage stores found and no gateway DSN supplied")
	}
	return r, nil
}
