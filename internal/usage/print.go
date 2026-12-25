package usage

import (
	"fmt"
	"html/template"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
)

const notice = "Sources overlap. Do not sum across sources. Cache reads are included in input. Paseo counts launches, not requests."

func (r Report) Text(out io.Writer) error {
	w := &strings.Builder{}
	fmt.Fprintf(w, "%s to %s\n%s\n", r.Start.Format(time.RFC3339), r.End.Format(time.RFC3339), notice)
	for _, s := range r.Sources {
		fmt.Fprintf(w, "\n%s: %d %s\n", s.Name, s.Total.Events, s.Unit)
		if f := s.Fanout; f != nil {
			fmt.Fprintf(w, "Distinct IDs: %d sessions, %d agents, %d requests\n", f.Sessions, f.Agents, f.Requests)
			for _, b := range f.Budgets {
				fmt.Fprintf(w, "%s: %d of %d sessions over %d (peak %d, report only)\n", b.Metric, b.Over, f.Sessions, b.Limit, b.Peak)
			}
		}
		fmt.Fprintln(w, "PROJECT / CALLER\tMODEL\tEVENTS\tSUBAGENT\tINPUT\tCACHE READ\tOUTPUT")
		for _, row := range s.Rows {
			fmt.Fprintf(w, "%s\t%s\t%d\t%d\t%d\t%d\t%d\n", row.Project, row.Model, row.Events, row.SubagentEvents, row.Input, row.CacheRead, row.Output)
		}
		fmt.Fprintf(w, "Total\t\t%d\t%d\t%d\t%d\t%d\n", s.Total.Events, s.Total.SubagentEvents, s.Total.Input, s.Total.CacheRead, s.Total.Output)
	}
	if len(r.Skipped) > 0 {
		fmt.Fprintf(w, "\nNot configured: %s\n", strings.Join(r.Skipped, ", "))
	}
	tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	if _, err := io.WriteString(tw, w.String()); err != nil {
		return err
	}
	return tw.Flush()
}

func digits(n int64) string {
	s := strconv.FormatInt(n, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

var dashboard = template.Must(template.New("usage").Funcs(template.FuncMap{"digits": digits}).Parse(`<!doctype html>
<html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>Convergence usage</title>
<style>
body{font:16px system-ui;margin:2em auto;padding:0 1em;max-width:74em;color:#17334a;background:#f5f8fc}
section{overflow:auto;margin:1em 0;background:white;border:1px solid #d1dae5;border-radius:8px;padding:1em}
h2{font-size:1.1em;margin:0 0 .8em}table{width:100%;border-collapse:collapse;font-variant-numeric:tabular-nums}
td,th{text-align:right;padding:.5em;border-bottom:1px solid #e5edf6}td:nth-child(-n+2),th:nth-child(-n+2){text-align:left}
tfoot,th{background:#e5f0ff;font-weight:bold}tbody tr:hover{background:#f4f8ff}
meter{width:6em;vertical-align:middle}nav{display:flex;gap:.7em;flex-wrap:wrap}a{color:#135694}
</style>
<h1>Convergence usage</h1>
<p>{{.Start.UTC.Format "2006-01-02 15:04:05"}} to {{.End.UTC.Format "2006-01-02 15:04:05"}} UTC</p>
<p>` + notice + `</p>
<nav>{{range .Sources}}<a href="#{{.Name}}">{{.Name}} ({{digits .Total.Events}})</a>{{end}}</nav>
{{range .Sources}}<section id="{{.Name}}"><h2>{{.Name}}: {{digits .Total.Events}} {{.Unit}}</h2>
{{with .Fanout}}<p>Distinct IDs: {{.Sessions}} sessions, {{.Agents}} agents, {{.Requests}} requests</p>
{{$sessions := .Sessions}}{{range .Budgets}}<p>{{.Metric}}: {{.Over}} of {{$sessions}} sessions over {{.Limit}} (peak {{.Peak}}, report only)</p>{{end}}{{end}}
<table><thead><tr><th>Project / caller<th>Model<th>Event share<th>Events<th>Subagent<th>Input<th>Cache read<th>Output</tr></thead>
<tbody>{{$total := .Total.Events}}{{range .Rows}}<tr><td>{{.Project}}<td>{{.Model}}<td>{{if $total}}<meter max="{{$total}}" value="{{.Events}}"></meter>{{end}}{{template "counts" .Counts}}</tr>{{end}}</tbody>
<tfoot><tr><td colspan="3">Total{{template "counts" .Total}}</tr></tfoot></table></section>{{end}}
{{if .Skipped}}<p>Not configured: {{range .Skipped}}{{.}} {{end}}</p>{{end}}
</html>
{{define "counts"}}<td>{{digits .Events}}<td>{{digits .SubagentEvents}}<td>{{digits .Input}}<td>{{digits .CacheRead}}<td>{{digits .Output}}{{end}}`))

func (r Report) HTML(out io.Writer) error {
	return dashboard.Execute(out, r)
}
