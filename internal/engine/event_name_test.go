package engine

import (
	"context"
	"github.com/GuanceCloud/cliutils/point"
	"testing"
	"time"
	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
	"zabbix-proxy/internal/wire"
)

func eventPoints(t *testing.T, results []store.Result) []*point.Point {
	t.Helper()
	var out []*point.Point
	for _, r := range results {
		for _, o := range r.Outputs {
			if o.Category != "keyevent" {
				continue
			}
			d := point.GetDecoder(point.WithDecEncoding(point.Protobuf))
			points, err := d.Decode(o.Payload)
			point.PutDecoder(d)
			if err != nil {
				t.Fatal(err)
			}
			for _, p := range points {
				if p.GetTag("event_kind") == "trigger_problem" || p.GetTag("event_kind") == "trigger_recovery" {
					out = append(out, p)
				}
			}
		}
	}
	return out
}
func TestEventNameAndMultiValueTagsSurviveRestart(t *testing.T) {
	ctx := context.Background()
	e, snap, path := semanticEngine(t, config.Host{VisibleName: "Shown host", Tags: config.Tags{"scope": {"host"}}, Items: []config.Item{{Key: "x", ValueType: "uint", Tags: config.Tags{"scope": {"item"}}}}, Triggers: []config.Trigger{{ID: "x", Name: "Definition", EventName: "{HOST.NAME}: {ITEM.KEY}={ITEM.VALUE}; {?last(/{HOST.HOST}/{ITEM.KEY})*2}", Expression: "last(//x)>0", ManualClose: true, Tags: config.Tags{"scope": {"trigger", "host"}}}}})
	points := eventPoints(t, feedSemantic(t, e, snap, "x", "3", 1700000000, 0))
	if len(points) != 1 || points[0].Get("df_title") != "Shown host: {ITEM.KEY}=3; 6" || points[0].GetTag("scope") != `["host","item","trigger"]` {
		t.Fatal(points)
	}
	problems, err := e.Store.Problems(ctx)
	if err != nil || len(problems) != 1 || problems[0].Name != "Shown host: {ITEM.KEY}=3; 6" {
		t.Fatal(problems, err)
	}
	e.Store.Close()
	s, err := store.Open(path, 10000)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	e = &Engine{Store: s}
	if _, err = s.QueueProblemClose(ctx, "h", store.ProblemClose{TriggerID: "x", Fault: problems[0].Fault}); err != nil {
		t.Fatal(err)
	}
	points = eventPoints(t, drainSemantic(t, e))
	if len(points) != 1 || points[0].Get("df_title") != problems[0].Name {
		t.Fatal(points)
	}
}
func TestEventExpressionDoesNotExpandSampleAsMacro(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "text", ValueType: "text"}}, Triggers: []config.Trigger{{ID: "text", EventName: "{?last(//text)}", Expression: `length(last(//text))>0`}}})
	points := eventPoints(t, feedSemantic(t, e, snap, "text", "{HOST.HOST}", time.Now().Unix(), 0))
	if len(points) != 1 || points[0].Get("df_title") != "{HOST.HOST}" {
		t.Fatal(points)
	}
}

func TestExpressionMacroFormattingAndFunctionValues(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "x", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "x", EventName: `{{?last(//x)/7}.fmtnum(3)}|{FUNCTION.VALUE1}|{FUNCTION.VALUE2}|{?count(//x,#1)-last(//x)}`, Expression: `last(//x)>0 and count(//x,#1)>0`}}})
	points := eventPoints(t, feedSemantic(t, e, snap, "x", "3", 1700000000, 0))
	if len(points) != 1 || points[0].Get("df_title") != "0.429|3|1|-2" {
		t.Fatal(points)
	}
}

func TestEventValuesDistinguishTimestampFromLatestAndKeepMacroTextLiteral(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: "text", ValueType: "text"}}, Triggers: []config.Trigger{{ID: "text", Name: "Text", EventName: `{ITEM.VALUE}|{ITEM.LASTVALUE}|{?length(last(//text))}`, Expression: `length(last(//text))>0`}}})
	feedSemantic(t, e, snap, "text", "future", 1700000010, 0)
	// Recover first so the late problem sample emits a fresh event.
	feedSemantic(t, e, snap, "text", "", 1700000005, 0)
	points := eventPoints(t, feedSemantic(t, e, snap, "text", "{HOST.HOST}", 1700000006, 0))
	if len(points) != 1 || points[0].Get("df_title") != "{HOST.HOST}|future|11" {
		t.Fatal(points)
	}
}

func TestFallbackEventNameUsesGenerationDateInServerTimezone(t *testing.T) {
	e, snap, _ := semanticEngine(t, config.Host{Timezone: "Asia/Singapore", Items: []config.Item{{Key: "x", ValueType: "uint"}}, Triggers: []config.Trigger{{ID: "x", Name: `Fallback {TIME} {{TIME}.fmttime("%w")} {FUNCTION.VALUE1}`, Expression: `last(//x)>0`}}})
	e.eventClock = func() time.Time { return time.Date(2026, 11, 8, 23, 30, 0, 0, time.UTC) }
	points := eventPoints(t, feedSemantic(t, e, snap, "x", "3", 1700000000, 0))
	if len(points) != 1 {
		t.Fatal(points)
	}
	if points[0].Get("df_title") != "Fallback 07:30:00 1 3" {
		t.Fatal(points[0].Get("df_title"))
	}
}

func TestEventLogMetadataRequiresWindowsItem(t *testing.T) {
	for _, tc := range []struct{ key, want string }{
		{"eventlog[Application]", "Provider|4|4625|2023.11.14"},
		{"log[app.log]", "*UNKNOWN*|*UNKNOWN*|*UNKNOWN*|2023.11.14"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			e, snap, _ := semanticEngine(t, config.Host{Items: []config.Item{{Key: tc.key, ValueType: "log"}}, Triggers: []config.Trigger{{ID: "log", EventName: `{ITEM.LOG.SOURCE}|{ITEM.LOG.NSEVERITY}|{ITEM.LOG.EVENTID}|{ITEM.LOG.DATE}`, Expression: `length(last(//` + tc.key + `))>0`}}})
			text := "message"
			if _, failed, err := e.Store.Accept(context.Background(), snap, "h", "", []wire.Value{{Key: tc.key, Value: &text, Clock: 1700000010, Timestamp: 1700000000, Source: "Provider", Severity: 4, EventID: 4625}}); err != nil || failed != 0 {
				t.Fatal(failed, err)
			}
			points := eventPoints(t, drainSemantic(t, e))
			if len(points) != 1 {
				t.Fatal(points)
			}
			if got := points[0].Get("df_title"); got != tc.want {
				t.Fatal(got, tc.want)
			}
		})
	}
}
