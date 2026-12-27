// Package farm runs an nsh app's own tests (`nsh test`) on a device, against a
// backend made for that run: the entry of the app's cloud.ts on a database
// file that starts with the project's members and no records.
//
// One bundle (Pack) is what runs everywhere: on this machine, on a virtual
// machine, on the host next to a phone in a device farm. Run unpacks it and
// does the same thing in each place.
package farm

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"nshc/internal/backend"
	"nshc/internal/entry"
	"nshc/internal/files"
	"nshc/internal/gen"
	"nshc/internal/project"
)

// Devices are the places `nsh test` runs an app: headless, or one of the
// development hosts it takes with --target.
var Devices = []string{"headless", "macos", "linux", "windows", "gpui", "tui", "web", "ios", "android", "catalyst"}

// MaxBundle is the most a bundle may weigh: source files, not build output.
const MaxBundle = 200 << 20

// skipped are directories that are never part of an app's sources.
var skipped = []string{".git", ".nsh", ".nshc", "node_modules", "generated", "target"}

// Pack zips the app in dir: the files git would commit (tracked, and new ones
// it does not ignore), or without git every file outside build and state
// directories. The members file goes in as cloud.members.json, whichever path
// it has here.
func Pack(ctx context.Context, dir, membersPath string) ([]byte, error) {
	files, err := sources(ctx, dir)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name string, b []byte) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	}
	for _, f := range files {
		if f == project.MembersFile {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if err != nil {
			return nil, err
		}
		if err := add(f, b); err != nil {
			return nil, err
		}
		if buf.Len() > MaxBundle {
			return nil, fmt.Errorf("the app's sources pass %d MB at %s; a bundle carries sources, not build output: ignore what is built (.gitignore)", MaxBundle>>20, f)
		}
	}
	if membersPath == "" {
		membersPath = filepath.Join(dir, project.MembersFile)
	}
	m, err := os.ReadFile(membersPath)
	if err != nil {
		return nil, err
	}
	if err := add(project.MembersFile, m); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func sources(ctx context.Context, dir string) ([]string, error) {
	var files []string
	keep := func(rel string) bool {
		for p := range strings.SplitSeq(rel, "/") {
			if slices.Contains(skipped, p) {
				return false
			}
		}
		st, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
		return err == nil && st.Mode().IsRegular()
	}
	c := exec.CommandContext(ctx, "git", "ls-files", "-co", "--exclude-standard", "-z")
	c.Dir = dir
	if out, err := c.Output(); err == nil {
		for f := range strings.SplitSeq(string(out), "\x00") {
			if f != "" && keep(f) {
				files = append(files, f)
			}
		}
	} else {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && path != dir && slices.Contains(skipped, d.Name()) {
				return filepath.SkipDir
			}
			if rel, _ := filepath.Rel(dir, path); !d.IsDir() && keep(filepath.ToSlash(rel)) {
				files = append(files, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(files)
	if !slices.Contains(files, "cloud.ts") || !slices.Contains(files, "nsh.json") {
		return nil, errors.New("the bundle needs the app's nsh.json and cloud.ts, and git ignores one of them here")
	}
	return files, nil
}

// Unpack writes a bundle into dir, which it makes.
func Unpack(bundle []byte, dir string) error {
	zr, err := zip.NewReader(bytes.NewReader(bundle), int64(len(bundle)))
	if err != nil {
		return err
	}
	var total int64
	for _, f := range zr.File {
		name := strings.TrimSuffix(f.Name, "/")
		if name == "" {
			continue
		}
		if !filepath.IsLocal(filepath.FromSlash(name)) {
			return fmt.Errorf("bundle: %q leaves the directory", f.Name)
		}
		if f.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("bundle: %q is a symlink", f.Name)
		}
		path := filepath.Join(dir, filepath.FromSlash(name))
		if f.FileInfo().IsDir() || strings.HasSuffix(f.Name, "/") {
			if err := os.MkdirAll(path, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		r, err := f.Open()
		if err != nil {
			return err
		}
		rem := int64(MaxBundle) - total
		b, err := io.ReadAll(io.LimitReader(r, rem+1))
		r.Close()
		if err != nil {
			return err
		}
		total += int64(len(b))
		if total > int64(MaxBundle) {
			return fmt.Errorf("bundle exceeds %d MB uncompressed", MaxBundle>>20)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Run is one device's run of an unpacked bundle.
type Run struct {
	// Dir holds the unpacked bundle. Run writes in it: the generated client
	// and one line of nsh.json. It is a copy, never the developer's directory.
	Dir    string
	Device string
	// Code is the sign-in code every member gets from this run's backend.
	Code string
	// Headless adds --headless to a run on a development host: nothing shows
	// on a screen, and on Linux the display is a virtual one.
	Headless bool
	// Serial is the device or simulator `nsh test --device` takes, if any.
	Serial string
	// Pass goes to `nsh test` after nshc's own arguments.
	Pass           []string
	Stdout, Stderr io.Writer
}

// Do runs the tests. A nil error means every test passed.
func (r Run) Do(ctx context.Context) error {
	if !slices.Contains(Devices, r.Device) {
		return fmt.Errorf("%s is not a device nsh test runs on; choose from %s", r.Device, strings.Join(Devices, ", "))
	}
	nsh, err := exec.LookPath("nsh")
	if err != nil {
		return errors.New("nsh is not on PATH (https://nsh.dev/docs/installation)")
	}
	p, err := project.Load(r.Dir, "")
	if err != nil {
		return err
	}

	// The backend: the app's model in a database file of this run alone.
	state, err := os.MkdirTemp("", "nshc-farm-db-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(state)
	b, err := backend.OpenD1Run(p.App, filepath.Join(state, "run.sqlite"))
	if err != nil {
		return err
	}
	defer b.Close()
	if err := b.Apply(ctx, backend.StateOpen); err != nil {
		return err
	}
	d, err := b.PlanMembers(ctx, p.Members.Emails())
	if err != nil {
		return err
	}
	if err := b.ApplyMembers(ctx, d); err != nil {
		return err
	}
	store, err := files.NewDir(filepath.Join(state, "files"))
	if err != nil {
		return err
	}
	h, err := entry.New(b, entry.Options{Storages: p.App.Storages(), Files: store, DevCode: r.Code, StartFloor: entry.DefaultStartFloor, Origins: p.App.Origins, DevOrigins: true})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	defer srv.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	origin := fmt.Sprintf("http://127.0.0.1:%d", port)

	// The app: its client compiled with this backend's address, and that host
	// among the ones its manifest lets it reach.
	for name, text := range map[string]string{"cloud.ts": gen.Client(p.App, origin), "nsh-cloud.d.ts": gen.Decls} {
		path := filepath.Join(r.Dir, "generated", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			return err
		}
	}
	if err := allowHost(filepath.Join(r.Dir, "nsh.json"), "127.0.0.1"); err != nil {
		return err
	}

	if r.Device == "android" {
		// A device's loopback is its own; this makes the port this machine's.
		adb, err := exec.LookPath("adb")
		if err != nil {
			return errors.New("android: adb is not on PATH, and the device reaches the backend through `adb reverse`")
		}
		args := []string{}
		if r.Serial != "" {
			args = append(args, "-s", r.Serial)
		}
		fwd := fmt.Sprintf("tcp:%d", port)
		if out, err := exec.CommandContext(ctx, adb, append(args, "reverse", fwd, fwd)...).CombinedOutput(); err != nil {
			return fmt.Errorf("adb reverse %s: %v: %s", fwd, err, strings.TrimSpace(string(out)))
		}
		defer exec.Command(adb, append(args, "reverse", "--remove", fwd)...).Run()
	}

	args := []string{"test"}
	if r.Device != "headless" {
		args = append(args, "--target", r.Device)
		if r.Headless {
			args = append(args, "--headless")
		}
		if r.Serial != "" {
			args = append(args, "--device", r.Serial)
		}
	}
	c := exec.CommandContext(ctx, nsh, append(args, r.Pass...)...)
	c.Dir = r.Dir
	c.Stdout, c.Stderr = r.Stdout, r.Stderr
	c.Env = append(os.Environ(), "NSHC_FARM_ENDPOINT="+origin, "NSHC_FARM_CODE="+r.Code)
	if runtime.GOOS != "windows" {
		c.Cancel = func() error { return c.Process.Signal(os.Interrupt) }
	}
	c.WaitDelay = 10 * time.Second
	if err := c.Run(); err != nil {
		var xe *exec.ExitError
		if errors.As(err, &xe) {
			return fmt.Errorf("nsh %s: exit %d", strings.Join(args, " "), xe.ExitCode())
		}
		return err
	}
	return nil
}

// allowHost adds host to capabilities.network.hosts of the manifest at path,
// if it is not there.
func allowHost(path, host string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("nsh.json: %w", err)
	}
	caps, _ := m["capabilities"].(map[string]any)
	if caps == nil {
		caps = map[string]any{}
	}
	network, _ := caps["network"].(map[string]any)
	if network == nil {
		network = map[string]any{}
	}
	hosts, _ := network["hosts"].([]any)
	if slices.Contains(hosts, any(host)) {
		return nil
	}
	network["hosts"] = append(hosts, host)
	caps["network"] = network
	m["capabilities"] = caps
	out, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

// Result is what one device's run came to, as a remote host reports it.
type Result struct {
	Device  string  `json:"device"`
	OK      bool    `json:"ok"`
	Note    string  `json:"note,omitempty"`
	Seconds float64 `json:"seconds"`
}
