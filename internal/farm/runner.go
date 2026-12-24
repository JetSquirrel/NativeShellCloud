package farm

import (
	"compress/gzip"
	"embed"
	"fmt"
	"io"
)

// runnerBin holds nshc-runner built for the systems runs are sent to,
// gzipped, put there by `make build`.
//
//go:embed runnerbin
var runnerBin embed.FS

// RunnerGz returns nshc-runner for goos/goarch, gzipped as it is carried.
func RunnerGz(goos, goarch string) ([]byte, error) {
	b, err := runnerBin.ReadFile("runnerbin/runner-" + goos + "-" + goarch + ".gz")
	if err != nil {
		return nil, fmt.Errorf("this nshc carries no runner for %s/%s; build it with `make build`", goos, goarch)
	}
	return b, nil
}

// Runner returns nshc-runner for goos/goarch.
func Runner(goos, goarch string) ([]byte, error) {
	f, err := runnerBin.Open("runnerbin/runner-" + goos + "-" + goarch + ".gz")
	if err != nil {
		return nil, fmt.Errorf("this nshc carries no runner for %s/%s; build it with `make build`", goos, goarch)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(zr)
}
