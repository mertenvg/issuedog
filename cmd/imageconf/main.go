// Command imageconf merges the image's extra tools from their three layers
// and writes each merged list for the Dockerfile to install (docs/running.md,
// Extra tools in the image).
//
//	imageconf -dir DIR -out DIR -apt "$IMAGE_APT_PACKAGES" -go "$IMAGE_GO_TOOLS"
//
// It reads image.conf.yaml and local.conf.yaml at the root of -dir, takes
// -apt and -go as the settings file's lines, and writes apt-packages and
// go-tools under -out, one entry per line. It exits 1, naming the file or
// the line and the key or entry, when a layer is malformed.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mertenvg/issuedog/internal/imageconf"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "imageconf: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fl := flag.NewFlagSet("imageconf", flag.ContinueOnError)
	dir := fl.String("dir", ".", "the checkout the image is built from")
	out := fl.String("out", "", "the directory the merged lists are written to")
	apt := fl.String("apt", "", "the settings file's "+imageconf.AptLine+" line")
	goTools := fl.String("go", "", "the settings file's "+imageconf.GoLine+" line")
	if err := fl.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if *out == "" {
		return errors.New("want -out")
	}
	lists, err := imageconf.Load(*dir, *apt, *goTools)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	for name, entries := range map[string][]string{"apt-packages": lists.AptPackages, "go-tools": lists.GoTools} {
		var b strings.Builder
		for _, e := range entries {
			b.WriteString(e + "\n")
		}
		if err := os.WriteFile(filepath.Join(*out, name), []byte(b.String()), 0o644); err != nil {
			return err
		}
	}
	return nil
}
