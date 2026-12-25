package usage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"

	_ "github.com/lib/pq"
)

// Only numeric Unix millisecond boundaries are substituted. Keep message text,
// session titles and prompts out of the sqlite3 output.
const copilotQuery = `
WITH events AS (
  SELECT e.session_id, e.model, e.agent_id, e.parent_tool_call_id, e.input_tokens,
         e.cache_read_tokens, e.output_tokens,
         row_number() OVER (PARTITION BY coalesce(e.event_id, e.id) ORDER BY e.id) AS n
  FROM assistant_usage_events e
  WHERE julianday(e.created_at) >= julianday($start/1000.0,'unixepoch')
    AND julianday(e.created_at) < julianday($end/1000.0,'unixepoch')
)
SELECT s.cwd AS dir, e.model, count(*) AS events,
       sum(e.agent_id IS NOT NULL OR e.parent_tool_call_id IS NOT NULL) AS subagent_events,
       sum(e.input_tokens) AS input_tokens, sum(e.cache_read_tokens) AS cache_read_tokens,
       sum(e.output_tokens) AS output_tokens
FROM events e LEFT JOIN sessions s ON e.session_id=s.id
WHERE n=1 GROUP BY 1,2`

const openCodeQuery = `
SELECT s.directory AS dir, json_extract(m.data,'$.providerID') || '/' || json_extract(m.data,'$.modelID') AS model,
       count(*) AS events, sum(s.parent_id IS NOT NULL) AS subagent_events,
       sum(coalesce(json_extract(m.data,'$.tokens.input'),0)
         + coalesce(json_extract(m.data,'$.tokens.cache.read'),0)
         + coalesce(json_extract(m.data,'$.tokens.cache.write'),0)) AS input_tokens,
       sum(json_extract(m.data,'$.tokens.cache.read')) AS cache_read_tokens,
       sum(json_extract(m.data,'$.tokens.output')) AS output_tokens
FROM message m LEFT JOIN session s ON m.session_id=s.id
WHERE m.time_created >= $start AND m.time_created < $end
  AND json_extract(m.data,'$.role')='assistant'
GROUP BY 1,2`

const hermesQuery = `
SELECT source AS channel, model, sum(api_call_count) AS events,
       sum(CASE WHEN parent_session_id IS NOT NULL THEN api_call_count ELSE 0 END) AS subagent_events,
       sum(coalesce(input_tokens,0)+coalesce(cache_read_tokens,0)+coalesce(cache_write_tokens,0)) AS input_tokens,
       sum(cache_read_tokens) AS cache_read_tokens, sum(output_tokens) AS output_tokens
FROM sessions WHERE started_at >= $start/1000.0 AND started_at < $end/1000.0
GROUP BY 1,2`

func sqlite(name, unit, query string) func(context.Context, string, Window) (Source, error) {
	return func(ctx context.Context, path string, w Window) (Source, error) {
		q := strings.NewReplacer(
			"$start", strconv.FormatInt(w.Start.UnixMilli(), 10),
			"$end", strconv.FormatInt(w.End.UnixMilli(), 10),
		).Replace(query)
		cmd := exec.CommandContext(ctx, "sqlite3", "-batch", "-readonly", "-init", os.DevNull, "-json", path, q)
		out, err := cmd.Output()
		if err != nil {
			return Source{}, fmt.Errorf("querying %s with sqlite3 (check client schema and sqlite3 version): %w", path, err)
		}
		var rows []struct {
			Dir     string `json:"dir"`
			Channel string `json:"channel"`
			Model   string `json:"model"`
			Counts
		}
		if len(out) != 0 {
			if err := json.Unmarshal(out, &rows); err != nil {
				return Source{}, fmt.Errorf("decoding sqlite3 results: %w", err)
			}
		}
		g := groups{}
		for _, row := range rows {
			project := projectName(row.Dir)
			if row.Channel != "" {
				project = row.Channel
			}
			g.add(project, row.Model, row.Counts)
		}
		return g.source(name, unit), nil
	}
}

const gatewayQuery = `
SELECT coalesce(nullif(agentgateway_user,''),agentgateway_group,''),
       gen_ai_operation_name || '/' || coalesce(gen_ai_provider_name,'') || '/' ||
         coalesce(nullif(gen_ai_response_model,''),gen_ai_request_model,''),
       count(*), coalesce(sum(input_tokens),0), coalesce(sum(cache_read_input_tokens),0),
       coalesce(sum(output_tokens),0)
FROM request_logs
WHERE completed_at >= $1 AND completed_at < $2
  AND gen_ai_operation_name IN ('chat','embeddings')
GROUP BY 1,2`

func gateway(ctx context.Context, dsn string, w Window) (groups, error) {
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return nil, fmt.Errorf("opening request log: %w", err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.QueryContext(ctx, gatewayQuery, w.Start, w.End)
	if err != nil {
		return nil, fmt.Errorf("querying request_logs: %w", err)
	}
	defer func() { _ = rows.Close() }()
	g := groups{}
	for rows.Next() {
		var caller, model string
		var c Counts
		if err := rows.Scan(&caller, &model, &c.Events, &c.Input, &c.CacheRead, &c.Output); err != nil {
			return nil, fmt.Errorf("reading usage: %w", err)
		}
		g.add(caller, model, c)
	}
	return g, rows.Err()
}
