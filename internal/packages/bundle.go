package packages

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// App is what an app's nsh.json says about its updates.
type App struct {
	ID      string `json:"id"`
	Updater struct {
		Source    string `json:"source"`
		PublicKey string `json:"publicKey"`
		Packages  struct {
			Roots  []string `json:"roots"`
			Source string   `json:"source"`
		} `json:"packages"`
	} `json:"updater"`
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)

// LoadApp reads dir's nsh.json.
func LoadApp(dir string) (*App, error) {
	b, err := os.ReadFile(filepath.Join(dir, "nsh.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errors.New("nshc package holds the packages of an nsh app, and this directory has no nsh.json")
	}
	if err != nil {
		return nil, err
	}
	var a App
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, fmt.Errorf("nsh.json: %w", err)
	}
	if !idRe.MatchString(a.ID) {
		return nil, fmt.Errorf("nsh.json: %q is not an app id such as com.example.app", a.ID)
	}
	return &a, nil
}

// Takes says what is missing in nsh.json for the app to take updates.
func (a *App) Takes() error {
	u := a.Updater
	var miss []string
	if u.PublicKey == "" {
		miss = append(miss, `"publicKey": the contents of keys/update.pub`)
	}
	if len(u.Packages.Roots) == 0 {
		miss = append(miss, `"packages": { "roots": [the contents of keys/root.pub] }`)
	}
	if u.Source != "runtime" && u.Packages.Source != "runtime" {
		miss = append(miss, `"source": "runtime"`)
	}
	if len(miss) > 0 {
		return fmt.Errorf("nsh.json: \"updater\" lacks\n  %s\nWithout them an installed app takes no update (https://nsh.dev/docs/ota-updates)", strings.Join(miss, "\n  "))
	}
	return nil
}

// ref is a file that a manifest names.
type ref struct {
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   *int64 `json:"size"`
}

type manifest struct {
	ID        string         `json:"id"`
	Notes     map[string]ref `json:"localizedNotes"`
	Platforms map[string]ref `json:"platforms"`
	Package   *struct {
		ref
		Version    string `json:"version"`
		Build      int64  `json:"build"`
		MinRuntime string `json:"minRuntime"`
		Deltas     []ref  `json:"deltas"`
	} `json:"package"`
}

// Bundle is a build as `nsh update-manifest` left it in a directory, read
// and checked: what is in it is what is uploaded.
type Bundle struct {
	Build
	Package string            // the name of the package's file
	data    map[string][]byte // the content of each of Files
}

const (
	manifestFile  = "latest.json"
	signatureFile = "latest.json.sig"
	// maxFile keeps a file within what is read into memory here.
	maxFile = 200 << 20
)

var (
	nameRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,199}$`)
	runtimeRe = regexp.MustCompile(`^(\d{1,6}(?:\.\d{1,6}){0,2})(?:[-+][0-9A-Za-z.+-]{1,64})?$`)
)

// runtimeOf is the numbers of an nsh version, "" when it is none.
func runtimeOf(version string) string {
	if m := runtimeRe.FindStringSubmatch(version); m != nil {
		return m[1]
	}
	return ""
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// checkSignature is what the app does before it reads a manifest: the key of
// "publicKey" signed these bytes, after a prefix that keeps the signature
// from standing for anything else.
func checkSignature(key string, manifest, signature []byte) error {
	pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(key))
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New(`nsh.json: "publicKey" is not the contents of a .pub file of nsh keygen`)
	}
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(signature)))
	if err != nil || !ed25519.Verify(pub, append([]byte("nsh-updater-manifest\x00"), manifest...), sig) {
		return fmt.Errorf(`%s was not signed with the key of "publicKey" in nsh.json: installed apps would refuse it`, manifestFile)
	}
	return nil
}

// Read reads the build in dir and checks it as an installed app will, so
// that what no app would take is not given out. verify checks the package's
// own signature against the app's roots.
func Read(ctx context.Context, app *App, dir string, verify Verifier) (*Bundle, error) {
	secret := ""
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(d.Name(), ".secret") {
			secret = path
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if secret != "" {
		// Only what the manifest names is uploaded, but a key has no business
		// in a directory that is handed around.
		return nil, fmt.Errorf("%s is a signing key. Keep it out of that directory; nothing was uploaded", secret)
	}
	b := &Bundle{data: map[string][]byte{}}
	b.Files = map[string]File{}
	add := func(name string) ([]byte, error) {
		path := filepath.Join(dir, name)
		st, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() || st.Size() > maxFile {
			return nil, fmt.Errorf("%s is not a file of at most %d MB", path, maxFile>>20)
		}
		c, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		b.data[name], b.Files[name] = c, File{SHA256: hash(c), Size: int64(len(c))}
		return c, nil
	}
	raw, err := add(manifestFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%s has no %s; `nsh update-manifest --package <file> --key <update key> -o %s` writes it", dir, manifestFile, dir)
	} else if err != nil {
		return nil, err
	}
	sig, err := add(signatureFile)
	if err != nil {
		return nil, fmt.Errorf("the manifest's signature: %w", err)
	}
	if err := checkSignature(app.Updater.PublicKey, raw, sig); err != nil {
		return nil, err
	}
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", manifestFile, err)
	}
	switch {
	case m.ID != app.ID:
		return nil, fmt.Errorf("%s is for %s, and this app is %s", manifestFile, m.ID, app.ID)
	case m.Package == nil:
		return nil, fmt.Errorf("%s names no package; pass --package to nsh update-manifest", manifestFile)
	case m.Package.Build < 1 || runtimeOf(m.Package.MinRuntime) == "":
		return nil, fmt.Errorf("%s: build %d, minRuntime %q", manifestFile, m.Package.Build, m.Package.MinRuntime)
	}
	refs := []ref{m.Package.ref}
	refs = append(refs, m.Package.Deltas...)
	for _, n := range m.Notes {
		refs = append(refs, n)
	}
	for on, p := range m.Platforms {
		if p.SHA256 != "" {
			return nil, fmt.Errorf("%s also offers a whole app for %s. nshc package takes packages only: write the manifest without archives", manifestFile, on)
		}
	}
	for _, r := range refs {
		if !nameRe.MatchString(r.URL) || strings.HasPrefix(r.URL, manifestFile) {
			return nil, fmt.Errorf("%s names %q, which is not a file next to it; write it without --base-url", manifestFile, r.URL)
		}
		c, err := add(r.URL)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s names %s, which is not in %s", manifestFile, r.URL, dir)
		} else if err != nil {
			return nil, err
		}
		if hash(c) != strings.ToLower(r.SHA256) || r.Size != nil && *r.Size != int64(len(c)) {
			return nil, fmt.Errorf("%s is not the file that %s names: one of the two was written again", filepath.Join(dir, r.URL), manifestFile)
		}
	}
	b.Number, b.Version, b.MinRuntime, b.Package = m.Package.Build, m.Package.Version, m.Package.MinRuntime, m.Package.URL
	if err := verify(ctx, filepath.Join(dir, b.Package), app, &b.Build); err != nil {
		return nil, err
	}
	return b, nil
}

// Verifier checks that an app with app's roots would run the package at path,
// and that it is the build r.
type Verifier func(ctx context.Context, path string, app *App, r *Build) error

// NshVerify asks the nsh command line.
func NshVerify(ctx context.Context, path string, app *App, r *Build) error {
	nsh, err := exec.LookPath("nsh")
	if err != nil {
		return errors.New("nshc package push checks the package with `nsh verify`, and there is no nsh on the path")
	}
	tmp, err := os.MkdirTemp("", "nshc-roots-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	args := []string{"verify", path}
	for i, root := range app.Updater.Packages.Roots {
		f := filepath.Join(tmp, fmt.Sprintf("%d.pub", i))
		if err := os.WriteFile(f, []byte(strings.TrimSpace(root)+"\n"), 0o600); err != nil {
			return err
		}
		args = append(args, "--root", f)
	}
	out, err := exec.CommandContext(ctx, nsh, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("installed apps would refuse the package: nsh verify: %s", strings.TrimSpace(string(out)))
	}
	if want := fmt.Sprintf("valid: %s %s (build %d),", app.ID, r.Version, r.Number); !strings.Contains(string(out), want) {
		return fmt.Errorf("the package is not the one %s describes (%s): nsh verify says %s", manifestFile, want, strings.TrimSpace(string(out)))
	}
	return nil
}
