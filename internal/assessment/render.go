package assessment

import (
	"encoding/json"
	"fmt"
	"io"
)

type stickyWriter struct {
	w   io.Writer
	err error
}

func (sw *stickyWriter) Write(p []byte) (int, error) {
	if sw.err != nil {
		return 0, sw.err
	}
	n, err := sw.w.Write(p)
	if err != nil {
		sw.err = err
	}
	return n, err
}

func Print(w io.Writer, value any, format string) error {
	if format == "json" {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(value)
	}
	if format != "text" {
		return fmt.Errorf("format must be json or text")
	}
	sw := &stickyWriter{w: w}
	w = sw
	report := func(r Report) {
		fmt.Fprintf(w, "Configuration: %s\nFull Zabbix compatibility: %t\nCandidate: %s\nGraph validation: %s\n", r.Status, r.FullyCompatible, r.CandidateHash, r.GraphValidation)
		if r.View == "active" {
			fmt.Fprintf(w, "Active revision: %d\nActive hash: %s\n", r.ActiveRevision, r.ActiveHash)
		}
		fmt.Fprintln(w, "Sources:")
		for _, s := range r.Sources {
			fmt.Fprintf(w, "  %s: %s (version %s)\n", s.Kind, s.Name, s.Version)
		}
		fmt.Fprintln(w, "Capabilities:")
		for _, c := range r.Capabilities {
			fmt.Fprintf(w, "  %-20s %-14s %s\n", c.Area, c.Status, c.Detail)
		}
		for _, d := range r.Diagnostics {
			fmt.Fprintf(w, "ERROR [%s] host=%s object=%s: %s\n  Action: %s\n", d.Code, d.Host, d.Object, d.Message, d.Action)
			if d.Location != nil {
				fmt.Fprintf(w, "  Source: %s:%d %s\n", d.Location.Source.Name, d.Location.Line, d.Location.Path)
			}
		}
		fmt.Fprintln(w, "Objects and field origins (last source wins):")
		for _, o := range r.Objects {
			fmt.Fprintf(w, "  %s %s/%s enabled=%t ref=%s\n", o.Kind, o.Host, o.Name, o.Enabled, o.Ref)
			for _, f := range o.Fields {
				fmt.Fprintf(w, "    %s <- %s:%d %s", f.Field, f.Winner.Source.Name, f.Winner.Line, f.Winner.Path)
				if len(f.Overridden) > 0 {
					fmt.Fprintf(w, " (overrides %d earlier definition(s))", len(f.Overridden))
				}
				fmt.Fprintln(w)
				for _, previous := range f.Overridden {
					fmt.Fprintf(w, "      overrides %s:%d %s\n", previous.Source.Name, previous.Line, previous.Path)
				}
			}
		}
	}
	switch v := value.(type) {
	case Report:
		report(v)
	case Preview:
		if v.Error != "" {
			fmt.Fprintln(w, "Error:", v.Error)
		}
		report(v.Report)
		if v.DatawayChange != nil {
			fmt.Fprintf(w, "DataWay: %s -> %s; batch %d -> %d; token file changed=%t; unacknowledged backlog uses the new target after apply\n", v.DatawayChange.Before.URL, v.DatawayChange.After.URL, v.DatawayChange.Before.Batch, v.DatawayChange.After.Batch, v.DatawayChange.Before.TokenFile != v.DatawayChange.After.TokenFile)
		}
		fmt.Fprintf(w, "Baseline: %s revision=%d\nPlan hash: %s\nRestart required: %v\nDiscovered objects retained: %d\nDiscovered objects reset: %d\n", v.Baseline, v.Revision, v.PlanHash, v.RestartRequired, v.DynamicRetained, v.DynamicReset)
		for _, rule := range v.DiscoveryChanges {
			fmt.Fprintf(w, "  discovery %s %s/%s: %s (%d items, %d triggers)\n", rule.Action, rule.Host, rule.Rule, rule.Reason, rule.Items, rule.Triggers)
		}
		for _, c := range v.Changes {
			fmt.Fprintf(w, "  %s %s %s/%s\n", c.Action, c.Kind, c.Host, c.Object)
			for _, f := range c.Fields {
				fmt.Fprintf(w, "    %s: %v -> %v\n", f.Field, f.Before, f.After)
			}
		}
	default:
		return fmt.Errorf("text rendering is unavailable for this response")
	}
	return sw.err
}
