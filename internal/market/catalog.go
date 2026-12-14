// Package market serves versioned, offline snapshots of the upstream templates tree.
package market

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed bundles/*.zip
var embedded embed.FS
var branches = map[string]string{"current": "master", "7": "release/7.0", "6": "release/6.0"}
var shaPattern = regexp.MustCompile("^[0-9a-f]{40}$")

const maxFile = 16 << 20

type Info struct {
	Branch   string    `json:"branch"`
	Revision string    `json:"revision"`
	Paths    []string  `json:"paths"`
	Checked  time.Time `json:"checked"`
	State    string    `json:"state"`
	Error    string    `json:"error,omitempty"`
}
type snapshot struct {
	Info
	files map[string]*zip.File
}
type Catalog struct {
	mu       sync.RWMutex
	versions map[string]*snapshot
	dir      string
	client   *http.Client
}

func New(dir string) (*Catalog, error) {
	c := &Catalog{dir: dir, versions: map[string]*snapshot{}, client: &http.Client{Timeout: 4 * time.Minute}}
	for version, branch := range branches {
		var snap *snapshot
		if b, err := os.ReadFile(filepath.Join(dir, version+".zip")); err == nil {
			snap, _ = load(b, branch)
		}
		if snap == nil {
			b, err := embedded.ReadFile("bundles/" + version + ".zip")
			if err != nil {
				return nil, err
			}
			snap, err = load(b, branch)
			if err != nil {
				return nil, err
			}
			snap.State = "内置快照"
		} else {
			snap.State = "本地同步副本"
		}
		c.versions[version] = snap
	}
	return c, nil
}
func included(name string) bool {
	if !strings.HasPrefix(name, "templates/") || path.Clean(name) != name {
		return false
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".yaml", ".yml", ".xml", ".json":
		return true
	}
	return false
}
func load(b []byte, branch string) (*snapshot, error) {
	z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		return nil, err
	}
	s := &snapshot{files: map[string]*zip.File{}}
	if err = json.Unmarshal([]byte(z.Comment), &s.Info); err != nil || s.Branch != branch || !shaPattern.MatchString(s.Revision) {
		return nil, errors.New("无效的模板版本")
	}
	s.Paths = nil
	for _, f := range z.File {
		if included(f.Name) {
			if f.UncompressedSize64 > maxFile {
				return nil, errors.New("模板过大")
			}
			s.files[f.Name] = f
			s.Paths = append(s.Paths, f.Name)
		}
	}
	if len(s.Paths) == 0 {
		return nil, errors.New("模板目录为空")
	}
	sort.Strings(s.Paths)
	return s, nil
}
func (c *Catalog) List() map[string]Info {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := map[string]Info{}
	for k, s := range c.versions {
		out[k] = s.Info
	}
	return out
}
func (c *Catalog) Read(version, name string) ([]byte, error) {
	c.mu.RLock()
	s := c.versions[version]
	var f *zip.File
	if s != nil {
		f = s.files[name]
	}
	c.mu.RUnlock()
	if f == nil {
		return nil, os.ErrNotExist
	}
	r, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(io.LimitReader(r, maxFile+1))
}
func (c *Catalog) get(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("GitHub HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}
func (c *Catalog) refresh(ctx context.Context, version, branch, previous string) (*snapshot, error) {
	r, err := c.get(ctx, "https://api.github.com/repos/zabbix/zabbix/commits/"+branch)
	if err != nil {
		return nil, err
	}
	var commit struct{ SHA string }
	err = json.NewDecoder(io.LimitReader(r, 8<<20)).Decode(&commit)
	r.Close()
	if err != nil || !shaPattern.MatchString(commit.SHA) {
		return nil, errors.New("GitHub 提交信息无效")
	}
	if commit.SHA == previous {
		return nil, nil
	}
	body, err := c.get(ctx, "https://codeload.github.com/zabbix/zabbix/tar.gz/"+commit.SHA)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	gz, err := gzip.NewReader(io.LimitReader(body, 256<<20))
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	archive := &io.LimitedReader{R: gz, N: 2 << 30}
	tr := tar.NewReader(archive)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	metadata, _ := json.Marshal(Info{Branch: branch, Revision: commit.SHA})
	zw.SetComment(string(metadata))
	total := int64(0)
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, e
		}
		_, name, _ := strings.Cut(h.Name, "/")
		if h.Typeflag != tar.TypeReg || (!included(name) && name != "COPYING" && name != "LICENSE") {
			continue
		}
		total += h.Size
		if total > 512<<20 || h.Size > maxFile {
			return nil, errors.New("模板快照超出大小限制")
		}
		dst, e := zw.Create(name)
		if e != nil {
			return nil, e
		}
		if _, e = io.Copy(dst, tr); e != nil {
			return nil, e
		}
	}
	// tar stops at its end markers. Read through the gzip trailer before
	// replacing the last working snapshot, including on truncated downloads.
	if _, err = io.Copy(io.Discard, archive); err != nil {
		return nil, err
	}
	if archive.N == 0 {
		return nil, errors.New("模板归档超出大小限制")
	}
	if err = zw.Close(); err != nil {
		return nil, err
	}
	snap, err := load(buf.Bytes(), branch)
	if err != nil {
		return nil, err
	}
	if err = os.MkdirAll(c.dir, 0700); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(c.dir, ".sync-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(buf.Bytes())
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(file.Name(), filepath.Join(c.dir, version+".zip"))
	}
	return snap, err
}
func (c *Catalog) Run(ctx context.Context) {
	timer := time.NewTimer(time.Second * 10)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		for _, version := range []string{"current", "7", "6"} {
			if ctx.Err() != nil {
				return
			}
			c.syncVersion(ctx, version)
		}
		timer.Reset(24 * time.Hour)
	}
}

func (c *Catalog) syncVersion(ctx context.Context, version string) {
	c.mu.Lock()
	old := c.versions[version]
	old.State = "同步中"
	previous := old.Revision
	c.mu.Unlock()
	snap, err := c.refresh(ctx, version, branches[version], previous)
	c.mu.Lock()
	if err == nil && snap != nil {
		c.versions[version] = snap
		old = snap
	}
	old.Checked = time.Now()
	old.Error = ""
	old.State = "已同步"
	if err != nil {
		old.State = "同步失败，使用本地快照"
		old.Error = err.Error()
	}
	c.mu.Unlock()
}
