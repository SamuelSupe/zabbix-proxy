package config

import (
	"gopkg.in/yaml.v3"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestIntervalSchedulingBoundaries(t *testing.T) {
	zone, _ := time.LoadLocation("Europe/Riga")
	cases := []struct{ interval, at, want string }{
		{"60;0/1-7,00:00-07:00", "2026-11-09T06:59:59+02:00", "2026-11-09T07:00:00+02:00"},
		{"60;10/1-7,09:00-18:00;5/1-7,12:00-13:00", "2026-11-09T12:00:00+02:00", "2026-11-09T12:00:05+02:00"},
		{"0;h3m30", "2017-10-29T03:30:00+03:00", "2017-10-29T03:30:00+02:00"},
		{"0;h3m30", "2017-03-26T02:59:59+02:00", "2017-03-27T03:30:00+03:00"},
		{"0;md1wd6", "1970-01-01T00:00:00+03:00", "1970-08-01T00:00:00+03:00"},
		{"0;s/2", "2026-11-09T12:00:00+02:00", "2026-11-09T12:00:02+02:00"},
	}
	for _, tc := range cases {
		t.Run(tc.interval+tc.at, func(t *testing.T) {
			i, e := ParseInterval(tc.interval)
			if e != nil {
				t.Fatal(e)
			}
			at, _ := time.Parse(time.RFC3339, tc.at)
			want, _ := time.Parse(time.RFC3339, tc.want)
			if got := i.Next(at.In(zone), 0); !got.Equal(want) {
				t.Fatal(got, want)
			}
		})
	}
	for _, v := range []string{"9223372036854775807", "NaNd", "1e99w", "0;0/1-7,00:00-24:00", "0;s1/2", "0;wd01-07", "0;h24", "0;h1h2", "0;md32", "0;"} {
		if _, e := ParseInterval(v); e == nil {
			t.Errorf("accepted invalid interval %q", v)
		}
	}
}

// Optional upstream fixture replay keeps the source/version explicit without
// vendoring Zabbix implementation code. Active nextcheck fixtures describe the
// Server queue, not the Agent scheduler, and are deliberately excluded here.
func TestNativeIntervalReference(t *testing.T) {
	root := os.Getenv("ZBX_INTERVAL_REFERENCE")
	if root == "" {
		t.Skip("set ZBX_INTERVAL_REFERENCE to upstream zbxexpr fixture directory")
	}
	f, e := os.Open(root + "/nextcheck.yaml")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	decoder := yaml.NewDecoder(f)
	count := 0
	for {
		var tc struct {
			Name string `yaml:"test case"`
			In   struct {
				Type                string `yaml:"item type"`
				Delay, Timezone, At string
			}
			Out struct{ Checks []string }
		}
		e := decoder.Decode(&tc)
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		if tc.In.Type != "ZABBIX" {
			continue
		}
		t.Run(tc.Name, func(t *testing.T) {
			layout := "2006-01-02 15:04:05 -07:00"
			at, e := time.Parse(layout, tc.In.At)
			if e != nil {
				t.Fatal(e)
			}
			zone, e := time.LoadLocation(strings.TrimPrefix(tc.In.Timezone, ":"))
			if e != nil {
				_, offset := at.Zone()
				zone = time.FixedZone(tc.In.Timezone, offset)
			}
			at = at.In(zone)
			interval, e := ParseInterval(tc.In.Delay)
			if e != nil {
				t.Fatal(e)
			}
			for _, v := range tc.Out.Checks {
				want, e := time.Parse(layout, v)
				if e != nil {
					t.Fatal(e)
				}
				at = interval.Next(at, 0)
				if !at.Equal(want) {
					t.Fatalf("next %s want %s", at, want)
				}
				count++
			}
		})
	}
	t.Logf("matched %d upstream nextcheck instants", count)
}

func TestNativeIntervalValidationReference(t *testing.T) {
	root := os.Getenv("ZBX_INTERVAL_REFERENCE")
	if root == "" {
		t.Skip("set ZBX_INTERVAL_REFERENCE")
	}
	f, e := os.Open(root + "/validate.yaml")
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	decoder := yaml.NewDecoder(f)
	count := 0
	for {
		var tc struct {
			Name string `yaml:"test case"`
			In   struct {
				Value string `yaml:"str"`
			}
			Out struct{ Return string }
		}
		e := decoder.Decode(&tc)
		if e == io.EOF {
			break
		}
		if e != nil {
			t.Fatal(e)
		}
		if strings.Contains(tc.In.Value, "{$") {
			continue
		}
		t.Run(tc.Name, func(t *testing.T) {
			_, e := ParseInterval(tc.In.Value)
			if (e == nil) != (tc.Out.Return == "SUCCEED") {
				t.Fatalf("interval %s error %v native %s", tc.In.Value, e, tc.Out.Return)
			}
		})
		count++
	}
	t.Logf("matched %d resolved upstream validation vectors", count)
}
