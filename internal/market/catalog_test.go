package market

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestRefreshKeepsCompleteOfflineSnapshot(t *testing.T) {
	dir := t.TempDir()
	c, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	path := "templates/os/linux/template_os_linux.yaml"
	if b, e := c.Read("7", path); e != nil || !bytes.Contains(b, []byte("zabbix_export")) {
		t.Fatal("missing embedded template", e)
	}
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	fixture := "zabbix_export:\n  version: '7.0'\n"
	if err = tw.WriteHeader(&tar.Header{Name: "zabbix-revision/" + path, Mode: 0644, Size: int64(len(fixture))}); err != nil {
		t.Fatal(err)
	}
	io.WriteString(tw, fixture)
	tw.Close()
	gz.Close()
	revision := strings.Repeat("a", 40)
	broken := false
	c.client.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		var body io.Reader = bytes.NewReader(archive.Bytes())
		if r.URL.Host == "api.github.com" {
			body = strings.NewReader(`{"sha":"` + revision + `"}`)
		} else if broken {
			// A complete tar can arrive before a truncated gzip trailer.
			body = bytes.NewReader(archive.Bytes()[:archive.Len()-4])
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(body)}, nil
	})
	c.syncVersion(t.Context(), "7")
	if c.List()["7"].Revision != revision {
		t.Fatal(c.List()["7"].Error)
	}
	revision = strings.Repeat("b", 40)
	broken = true
	c.syncVersion(t.Context(), "7")
	if info := c.List()["7"]; info.Error == "" || info.Revision == revision {
		t.Fatal("failed update replaced usable snapshot")
	}
	restarted, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if b, e := restarted.Read("7", path); e != nil || string(b) != fixture {
		t.Fatal("offline cache not restored", e)
	}
	if _, err = restarted.Read("7", "../COPYING"); err == nil {
		t.Fatal("accepted noncatalog path")
	}
}
