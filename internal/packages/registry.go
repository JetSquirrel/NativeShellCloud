// Package packages is the package registry: it holds the signed packages of
// nsh apps, and gives each app's released build to its installed copies. It is
// a bucket and a Worker that say which build an app gets. nsh makes, signs and
// checks the packages; no signing key ever comes here.
package packages

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"nshc/internal/files"
	"nshc/internal/model"
)

//go:embed worker.mjs
var worker []byte

// workerVersion goes up with every change of worker.mjs. Projects share the
// Worker, and one with an older nshc must not put the older one back.
const workerVersion = 1

//go:embed updates.ts
var updatesTS string

const (
	// ConfigFile is committed, and says where the app's updates are.
	ConfigFile = "cloud.package.json"
	// ClientFile is the module with which the app asks for them.
	ClientFile = "updates.ts"
	// Name is what the bucket and the Worker are called.
	Name = "nshc-packages"

	markerKey = "registry.json"
)

// Config is cloud.package.json. It holds no secret.
type Config struct {
	Version int    `json:"version"`
	App     string `json:"app"`
	Origin  string `json:"origin"` // the address in every app that is out
}

// File is one file of a build, under <app>/o/<sha256> in the bucket.
type File struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Build is one signed package with its manifest.
type Build struct {
	Number     int64  `json:"build"`
	Version    string `json:"version"`
	MinRuntime string `json:"minRuntime"`
	Pushed     int64  `json:"pushed"`             // Unix seconds
	Released   int64  `json:"released,omitempty"` // 0: apps were never given it
	// Model is the SHA-256 of the backend's model that cloud.ts declared at
	// the push, kept like a file; "" for an app without one.
	Model string          `json:"model,omitempty"`
	Files map[string]File `json:"files"`
}

// Index is <app>/index.json in the bucket: all that the Worker goes by.
type Index struct {
	Version int     `json:"version"`
	App     string  `json:"app"`
	Current int64   `json:"current"` // the build that apps are given, 0 before the first
	Builds  []Build `json:"builds"`
}

// Find returns the build with that number, nil when there is none.
func (x *Index) Find(build int64) *Build {
	for i := range x.Builds {
		if x.Builds[i].Number == build {
			return &x.Builds[i]
		}
	}
	return nil
}

// newest is the highest build that apps were ever given, 0 for none.
func (x *Index) newest() int64 {
	top := int64(0)
	for _, b := range x.Builds {
		if b.Released != 0 {
			top = max(top, b.Number)
		}
	}
	return top
}

// marker is registry.json: this bucket is a registry of nshc's.
type marker struct {
	Version int `json:"version"`
	Worker  int `json:"worker"`
}

// CheckOrigin takes an https origin with a hostname under a domain.
func CheckOrigin(s string) (*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || !strings.Contains(u.Hostname(), ".") || strings.ContainsAny(s, "'\\\n") {
		return nil, fmt.Errorf("%q must be an origin such as https://updates.example.com", s)
	}
	if strings.HasSuffix(u.Hostname(), ".workers.dev") {
		return nil, errors.New("use a hostname of a domain of yours: the address is in every app you ship, and a workers.dev one cannot move elsewhere")
	}
	return u, nil
}

// NewConfig is the config of app at origin, for a dir that has none or that
// one. Nothing is written yet.
func NewConfig(dir string, app *App, origin string) (*Config, error) {
	if _, err := CheckOrigin(origin); err != nil {
		return nil, err
	}
	c := &Config{Version: 1, App: app.ID, Origin: origin}
	if _, err := os.Lstat(filepath.Join(dir, ConfigFile)); err == nil {
		have, err := LoadConfig(dir, app)
		if err != nil {
			return nil, err
		}
		if have.Origin != origin {
			return nil, fmt.Errorf("%s says %s, and the apps that are out ask there. To give it up all the same, change it in %s and %s", ConfigFile, have.Origin, ConfigFile, ClientFile)
		}
		return have, CheckClient(dir, have)
	}
	if _, err := os.Lstat(filepath.Join(dir, ClientFile)); err == nil {
		return nil, fmt.Errorf("%s is there already, and nshc did not write it; move it away first", ClientFile)
	}
	return c, nil
}

// Save writes cloud.package.json and updates.ts into dir, where they are not
// there yet, and says which it wrote.
func (c *Config) Save(dir string) ([]string, error) {
	b, _ := json.MarshalIndent(c, "", "  ")
	ts := strings.NewReplacer("__ORIGIN__", c.Origin, "__APP__", c.App).Replace(updatesTS)
	var out []string
	for _, f := range []struct{ name, body string }{{ClientFile, ts}, {ConfigFile, string(b) + "\n"}} {
		h, err := os.OpenFile(filepath.Join(dir, f.name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return out, err
		}
		_, err = h.WriteString(f.body)
		if err := errors.Join(err, h.Close()); err != nil {
			return out, err
		}
		out = append(out, f.name)
	}
	return out, nil
}

// LoadConfig reads dir's cloud.package.json, for app.
func LoadConfig(dir string, app *App) (*Config, error) {
	b, err := os.ReadFile(filepath.Join(dir, ConfigFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("this app has no package registry yet; `nshc deploy --package-origin https://updates.<your domain>` sets it up")
	}
	if err != nil {
		return nil, err
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", ConfigFile, err)
	}
	if _, err := CheckOrigin(c.Origin); err != nil {
		return nil, fmt.Errorf("%s: %w", ConfigFile, err)
	}
	switch {
	case c.Version != 1:
		return nil, fmt.Errorf("%s: version %d is not known to this nshc", ConfigFile, c.Version)
	case c.App != app.ID:
		return nil, fmt.Errorf("%s is for %s, and nsh.json says %s", ConfigFile, c.App, app.ID)
	}
	return &c, nil
}

// CheckClient refuses a dir whose updates.ts asks another address: apps that
// took such a build would never hear of the next one. An app that asks from
// elsewhere in its code has no such file, and is not checked.
func CheckClient(dir string, c *Config) error {
	b, err := os.ReadFile(filepath.Join(dir, ClientFile))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, want := range []string{c.Origin, c.App} {
		if !strings.Contains(string(b), want) {
			return fmt.Errorf("%s does not name %s, as %s does: apps that take this build would get no other. Correct it, then publish and sign again", ClientFile, want, ConfigFile)
		}
	}
	return nil
}

// Cloud is the account that the bucket and the Worker are in.
type Cloud interface {
	Bucket(ctx context.Context) (*files.S3, error) // nil when there is none
	MakeBucket(ctx context.Context) (*files.S3, error)
	PutWorker(ctx context.Context, script []byte) error
	Attach(ctx context.Context, host string) error
}

// Registry is the package registry as one app uses it.
type Registry struct {
	App     *App
	Config  *Config
	Cloud   Cloud
	Confirm func(question string) bool
	Out     io.Writer
	// HTTP is how the public address is asked, and Wait how long it may take
	// to answer: a hostname that was just attached takes a while.
	HTTP *http.Client
	Wait time.Duration
}

func (p *Registry) printf(f string, a ...any) { fmt.Fprintf(p.Out, f, a...) }
func (p *Registry) row(label, f string, a ...any) {
	p.printf("%-12s %s\n", label, fmt.Sprintf(f, a...))
}
func (p *Registry) key(rest string) string { return p.Config.App + "/" + rest }

func (p *Registry) host() string {
	u, _ := url.Parse(p.Config.Origin) // checked where the config was read
	return u.Hostname()
}

// Init makes the bucket, the Worker and the hostname, or brings what is there
// up to date. It asks before it makes them, and gives nothing to any app.
func (p *Registry) Init(ctx context.Context) error {
	b, err := p.Cloud.Bucket(ctx)
	if err != nil {
		return err
	}
	if b == nil {
		p.row("Packages", "%s  · a private R2 bucket and a Worker, both %s, for all apps of the account", p.Config.Origin, Name)
		if !p.Confirm("Make them?") {
			return errors.New("cancelled; the package registry was not made")
		}
		if b, err = p.Cloud.MakeBucket(ctx); err != nil {
			return err
		}
		p.printf("✓ R2 bucket %s made · private\n", Name)
	}
	if err := p.putWorker(ctx, b, true); err != nil {
		return err
	}
	if err := p.Cloud.Attach(ctx, p.host()); err != nil {
		return err
	}
	err = p.until(ctx, func() error {
		res, err := p.get(ctx, p.Config.Origin+"/")
		if err != nil {
			return err
		}
		defer res.Body.Close()
		if res.Header.Get("nshc-packages") == "" {
			return fmt.Errorf("%s: HTTP %d, not from the Worker %s", p.Config.Origin, res.StatusCode, Name)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("the registry is made, and does not answer yet: %w\nRun the command again to go on", err)
	}
	p.printf("✓ Package registry answers at %s\n", p.host())
	return nil
}

// putWorker puts the Worker where the one there is older than this nshc's,
// and with again also where it is the same. Every app of the account is
// served by it, so the release of one app changes it only when it has to.
func (p *Registry) putWorker(ctx context.Context, b *files.S3, again bool) error {
	m, etag := marker{Version: 1}, ""
	switch o, err := b.Read(ctx, markerKey); {
	case errors.Is(err, files.ErrNotFound):
		all, err := b.List(ctx)
		if err != nil {
			return err
		}
		for k := range all {
			return fmt.Errorf("bucket %s is not a package registry: it has no %s and holds other things (%s). It was left alone", Name, markerKey, k)
		}
	case err != nil:
		return err
	default:
		if m, err = readMarker(o.Body); err != nil {
			return err
		}
		etag = o.ETag
	}
	if m.Worker > workerVersion || m.Worker == workerVersion && !again {
		return nil // a newer nshc's stays
	}
	if err := p.Cloud.PutWorker(ctx, worker); err != nil {
		return err
	}
	if m.Worker != workerVersion {
		m.Worker = workerVersion
		body, _ := json.Marshal(m)
		if _, err := b.Write(ctx, markerKey, body, etag); err != nil && !errors.Is(err, files.ErrChanged) {
			return err // changed: another project did the same just now
		}
	}
	return nil
}

func readMarker(b []byte) (marker, error) {
	var m marker
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("%s of bucket %s: %w", markerKey, Name, err)
	}
	if m.Version != 1 {
		return m, fmt.Errorf("the package registry is version %d, which this nshc does not know", m.Version)
	}
	return m, nil
}

// open returns the bucket, and the app's index with its version.
func (p *Registry) open(ctx context.Context) (*files.S3, *Index, string, error) {
	b, err := p.Cloud.Bucket(ctx)
	if err != nil {
		return nil, nil, "", err
	}
	none := fmt.Errorf("there is no package registry in this account yet; `nshc deploy --package-origin %s` makes it", p.Config.Origin)
	if b == nil {
		return nil, nil, "", none
	}
	o, err := b.Read(ctx, markerKey)
	if errors.Is(err, files.ErrNotFound) {
		return nil, nil, "", none
	}
	if err != nil {
		return nil, nil, "", err
	}
	if _, err := readMarker(o.Body); err != nil {
		return nil, nil, "", err
	}
	o, err = b.Read(ctx, p.key("index.json"))
	if errors.Is(err, files.ErrNotFound) {
		return b, &Index{Version: 1, App: p.Config.App}, "", nil
	}
	if err != nil {
		return nil, nil, "", err
	}
	var x Index
	if err := json.Unmarshal(o.Body, &x); err != nil {
		return nil, nil, "", fmt.Errorf("%s of bucket %s: %w", p.key("index.json"), Name, err)
	}
	if x.Version != 1 || x.App != p.Config.App {
		return nil, nil, "", fmt.Errorf("%s of bucket %s is version %d for %s, which this nshc does not take", p.key("index.json"), Name, x.Version, x.App)
	}
	return b, &x, o.ETag, nil
}

func (p *Registry) writeIndex(ctx context.Context, b *files.S3, x *Index, etag string) error {
	body, err := json.MarshalIndent(x, "", "  ")
	if err != nil {
		return err
	}
	_, err = b.Write(ctx, p.key("index.json"), body, etag)
	if errors.Is(err, files.ErrChanged) {
		return errors.New("somebody else changed this app's packages just now; look at `nshc package list`, and run this again")
	}
	return err
}

// List returns what the registry has of the app.
func (p *Registry) List(ctx context.Context) (*Index, error) {
	_, x, _, err := p.open(ctx)
	return x, err
}

// Push puts r into the registry. No app is given it: that is Release's.
// backend is the model that cloud.ts declares, nil without one.
func (p *Registry) Push(ctx context.Context, r *Bundle, backend *model.App) error {
	b, x, etag, err := p.open(ctx)
	if err != nil {
		return err
	}
	if have := x.Find(r.Number); have != nil && have.Released != 0 {
		if maps.Equal(have.Files, r.Files) {
			p.printf("Build %d is in the registry already, and released\n", r.Number)
			return nil
		}
		return fmt.Errorf("build %d is released, with other contents, and apps that have it would not take it again. Raise \"build\" in nsh.json, then publish and sign again", r.Number)
	}
	if top := x.newest(); r.Number < top {
		return fmt.Errorf("build %d is older than build %d, which apps were given, and an app takes only newer ones. Raise \"build\" in nsh.json above %d, then publish and sign again", r.Number, top, top)
	}
	in := r.Build
	in.Pushed = time.Now().Unix()
	total := int64(0)
	for _, name := range slices.Sorted(maps.Keys(r.Files)) {
		if err := p.put(ctx, b, r.Files[name].SHA256, r.data[name]); err != nil {
			return fmt.Errorf("upload %s: %w", name, err)
		}
		total += r.Files[name].Size
	}
	if backend != nil {
		body, err := json.Marshal(backend)
		if err != nil {
			return err
		}
		in.Model = hash(body)
		if err := p.put(ctx, b, in.Model, body); err != nil {
			return err
		}
	}
	// Pushed again before its release, a build is replaced.
	x.Builds = append(slices.DeleteFunc(x.Builds, func(o Build) bool { return o.Number == r.Number }), in)
	slices.SortFunc(x.Builds, func(a, b Build) int { return int(a.Number - b.Number) })
	if err := p.writeIndex(ctx, b, x, etag); err != nil {
		return err
	}
	p.printf("✓ Build %d  %s is in the registry · %d files, %d KB · no app gets it yet\n", r.Number, r.Version, len(r.Files), (total+1023)/1024)
	return nil
}

// Check says whether build can be released, on a backend that has the model
// have (nil: the app has none of nshc's). It changes nothing.
func (p *Registry) Check(ctx context.Context, build int64, have *model.App) error {
	b, x, _, err := p.open(ctx)
	if err != nil {
		return err
	}
	r := x.Find(build)
	if r == nil {
		return fmt.Errorf("build %d is not in the registry; `nshc package push <dist>` puts it there, `nshc package list` shows what is", build)
	}
	// Going back to a build that was released is how a bad one is stopped.
	// One that never was, below what apps were given, would reach only some.
	if top := x.newest(); r.Released == 0 && build < top {
		return fmt.Errorf("build %d is older than build %d, which apps were given, and an app takes only newer ones. Publish its code under a build above %d", build, top, top)
	}
	// Signed for the apps that nsh.json describes now, not only at the push.
	var signed [2][]byte
	for i, name := range []string{manifestFile, signatureFile} {
		o, err := b.Read(ctx, p.key("o/"+r.Files[name].SHA256))
		if err != nil {
			return fmt.Errorf("%s of build %d: %w", name, build, err)
		}
		signed[i] = o.Body
	}
	if err := checkSignature(p.App.Updater.PublicKey, signed[0], signed[1]); err != nil {
		return err
	}
	if r.Model == "" || have == nil {
		return nil
	}
	o, err := b.Read(ctx, p.key("o/"+r.Model))
	if err != nil {
		return fmt.Errorf("the backend model of build %d: %w", build, err)
	}
	var want model.App
	if err := json.Unmarshal(o.Body, &want); err != nil {
		return fmt.Errorf("the backend model of build %d: %w", build, err)
	}
	lacks, err := Lacks(have, &want)
	if err != nil {
		return fmt.Errorf("build %d was pushed with a cloud.ts that this one does not go with: %w", build, err)
	}
	if len(lacks) > 0 {
		return fmt.Errorf("build %d needs what this cloud.ts does not declare:\n  %s\nDeploy from the code it was pushed from; nothing was deployed", build, strings.Join(lacks, "\n  "))
	}
	return nil
}

// Lacks lists what an app made for the model want finds missing on a backend
// that has have. One that has more is no obstacle: older code keeps working.
func Lacks(have, want *model.App) ([]string, error) {
	if have.Digest() == want.Digest() {
		return nil, nil
	}
	if _, err := model.Evolution(want, have); err == nil {
		return nil, nil
	}
	changes, err := model.Evolution(have, want)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range changes {
		out = append(out, c.String())
	}
	return out, nil
}

// Release gives build to every installed app. An app is told of it only once
// its files have been seen to arrive at the public address, so whatever fails
// on the way leaves the apps with what they had. Run again, it goes on.
//
// A build below the current one, released before, stops the current one: no
// app goes back, as nsh takes only newer builds, and no other is given it.
func (p *Registry) Release(ctx context.Context, build int64, have *model.App) error {
	if err := p.Check(ctx, build, have); err != nil {
		return err
	}
	b, x, etag, err := p.open(ctx)
	if err != nil {
		return err
	}
	r := x.Find(build)
	if r == nil {
		return fmt.Errorf("build %d is not in the registry any more", build)
	}
	if x.Current == 0 {
		p.row("Apps get", "no update yet")
	} else {
		p.row("Apps get", "build %d", x.Current)
	}
	p.row("Package", "build %d  %s  · for nsh %s or newer", build, r.Version, r.MinRuntime)
	was, back := x.Current, build < x.Current
	question := fmt.Sprintf("Give build %d to every installed app? Those that take it keep it: it can be stopped, not taken back.", build)
	if back {
		question = fmt.Sprintf("Stop giving out build %d? Apps that took it keep it; the others are given build %d.", was, build)
	}
	if was == build {
		p.printf("Apps are given build %d already; its files and the address are checked\n", build)
	} else if !p.Confirm(question) {
		return errors.New("cancelled; apps are given what they were")
	}
	if err := p.putWorker(ctx, b, false); err != nil {
		return err
	}
	// By content: the build that is out may have a file of the same name.
	byHash := map[string]File{}
	for _, f := range r.Files {
		byHash[f.SHA256] = f
	}
	if err := p.arrives(ctx, r, byHash); err != nil {
		return fmt.Errorf("%w\nBuild %d is NOT released: apps are given what they were. Run the command again to go on", err, build)
	}
	p.printf("✓ The files arrive from %s as they were pushed\n", p.host())
	if was != build {
		x.Current = build
		if r.Released == 0 {
			r.Released = time.Now().Unix()
		}
		if err := p.writeIndex(ctx, b, x, etag); err != nil {
			return fmt.Errorf("build %d was not released: %w", build, err)
		}
	}
	if err := p.arrives(ctx, r, r.Files); err != nil {
		return fmt.Errorf("build %d is released, but the public address does not give it out as it should: %w", build, err)
	}
	if back {
		p.row("Stopped", "build %d  · apps that took it keep it until a newer build; the others get build %d", was, build)
		return nil
	}
	p.row("Released", "build %d  %s  · installed apps get it at their next check", build, r.Version)
	return nil
}

// put writes an object that is named after its content.
func (p *Registry) put(ctx context.Context, b *files.S3, sum string, body []byte) error {
	key := p.key("o/" + sum)
	_, err := b.Write(ctx, key, body, "")
	if !errors.Is(err, files.ErrChanged) {
		return err
	}
	o, err := b.Read(ctx, key)
	if err != nil {
		return err
	}
	if !bytes.Equal(o.Body, body) {
		return fmt.Errorf("the bucket has something else at %s, which only a hand other than nshc's can have put there", key)
	}
	return nil
}

// until tries f again until it works or the public address has had its time.
func (p *Registry) until(ctx context.Context, f func() error) error {
	deadline := time.Now().Add(p.Wait)
	for {
		err := f()
		if err == nil || time.Now().After(deadline) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(3*time.Second, p.Wait/10+time.Millisecond)):
		}
	}
}

// arrives asks the public address for files of r, as an app that has no
// update yet does, until each comes back as it was pushed.
func (p *Registry) arrives(ctx context.Context, r *Build, want map[string]File) error {
	runtime := runtimeOf(r.MinRuntime)
	if runtime == "" {
		return fmt.Errorf("build %d is for nsh %q, which is no version", r.Number, r.MinRuntime)
	}
	for name, f := range want {
		addr := fmt.Sprintf("%s/v1/%s/0/%s/0/%s", p.Config.Origin, p.Config.App, runtime, name)
		if err := p.until(ctx, func() error { return p.fetch(ctx, addr, f) }); err != nil {
			return err
		}
	}
	return nil
}

func (p *Registry) get(ctx context.Context, addr string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", addr, nil)
	if err != nil {
		return nil, err
	}
	return p.HTTP.Do(req)
}

func (p *Registry) fetch(ctx context.Context, addr string, want File) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	res, err := p.get(ctx, addr)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	got, err := io.ReadAll(io.LimitReader(res.Body, want.Size+1))
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", addr, err)
	case res.StatusCode != http.StatusOK:
		return fmt.Errorf("%s: HTTP %d", addr, res.StatusCode)
	case hash(got) != want.SHA256:
		return fmt.Errorf("%s: not the bytes that were pushed", addr)
	}
	return nil
}
