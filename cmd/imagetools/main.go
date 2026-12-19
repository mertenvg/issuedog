// Command imagetools merges the image's extra tools from their three layers
// and writes each merged list for the Dockerfile to install (docs/running.md,
// Extra tools in the image).
//
//	imagetools -dir DIR -out DIR -apt "$IMAGE_APT_PACKAGES" -go "$IMAGE_GO_TOOLS"
//
// It reads the image section of .issuedog/config.yaml and of
// .issuedog/config.local.yaml under -dir, takes -apt and -go as the settings
// file's lines, and writes apt-packages and go-tools under -out, one entry
// per line. It exits 1, naming the file, key or entry, when a layer is
// malformed.
package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/mertenvg/issuedog/internal/config"
)

// LocalPath is the local file beside the config, kept out of git, which
// holds only an image section.
const LocalPath = ".issuedog/config.local.yaml"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "imagetools: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fl := flag.NewFlagSet("imagetools", flag.ContinueOnError)
	dir := fl.String("dir", ".", "the checkout the image is built from")
	out := fl.String("out", "", "the directory the merged lists are written to")
	apt := fl.String("apt", "", "the settings file's IMAGE_APT_PACKAGES line")
	goTools := fl.String("go", "", "the settings file's IMAGE_GO_TOOLS line")
	if err := fl.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if *out == "" {
		return errors.New("want -out")
	}
	lists, err := merged(*dir, *apt, *goTools)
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

// merged reads the two files under dir, takes apt and goTools as the
// settings file's lines, and merges each list from the three layers in that
// order.
func merged(dir, apt, goTools string) (config.Image, error) {
	repo, err := readConfig(dir)
	if err != nil {
		return config.Image{}, err
	}
	local, err := readLocal(dir)
	if err != nil {
		return config.Image{}, err
	}
	settings := config.Image{AptPackages: strings.Fields(apt), GoTools: strings.Fields(goTools)}
	if err := config.ValidateAptPackages("IMAGE_APT_PACKAGES", settings.AptPackages); err != nil {
		return config.Image{}, err
	}
	if err := config.ValidateGoTools("IMAGE_GO_TOOLS", settings.GoTools); err != nil {
		return config.Image{}, err
	}
	return config.Image{
		AptPackages: merge(aptName, repo.AptPackages, local.AptPackages, settings.AptPackages),
		GoTools:     merge(goModule, repo.GoTools, local.GoTools, settings.GoTools),
	}, nil
}

// readConfig is the image section of .issuedog/config.yaml under dir, parsed
// and validated as the daemon does; a missing file names no tools.
func readConfig(dir string) (config.Image, error) {
	data, err := os.ReadFile(filepath.Join(dir, config.Path))
	if errors.Is(err, fs.ErrNotExist) {
		return config.Image{}, nil
	}
	if err != nil {
		return config.Image{}, err
	}
	c, err := config.Parse(data, "")
	if err != nil {
		return config.Image{}, err
	}
	return c.Image, nil
}

// localFile is .issuedog/config.local.yaml: an image section and nothing
// else.
type localFile struct {
	Image config.Image `yaml:"image"`
}

// readLocal is the image section of .issuedog/config.local.yaml under dir,
// decoded with known fields only and validated as the config's; a missing
// file names no tools.
func readLocal(dir string) (config.Image, error) {
	data, err := os.ReadFile(filepath.Join(dir, LocalPath))
	if errors.Is(err, fs.ErrNotExist) {
		return config.Image{}, nil
	}
	if err != nil {
		return config.Image{}, err
	}
	var local localFile
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&local); err != nil && !errors.Is(err, io.EOF) {
		return config.Image{}, fmt.Errorf("parse %s: %w", LocalPath, err)
	}
	switch err := dec.Decode(&yaml.Node{}); {
	case err == nil:
		return config.Image{}, fmt.Errorf("parse %s: more than one YAML document", LocalPath)
	case !errors.Is(err, io.EOF):
		return config.Image{}, fmt.Errorf("parse %s: %w", LocalPath, err)
	}
	if err := local.Image.Validate(); err != nil {
		return config.Image{}, fmt.Errorf("validate %s: %w", LocalPath, err)
	}
	return local.Image, nil
}

// merge adds each layer's entries in turn to a list that starts empty: an
// entry whose key is new is appended, and one whose key is in the list
// already replaces that entry in place, so the later layer's text wins.
func merge(key func(string) string, layers ...[]string) []string {
	var out []string
	at := map[string]int{}
	for _, layer := range layers {
		for _, e := range layer {
			if i, ok := at[key(e)]; ok {
				out[i] = e
				continue
			}
			at[key(e)] = len(out)
			out = append(out, e)
		}
	}
	return out
}

// aptName is the package an apt_packages entry names: the text before any =.
func aptName(entry string) string {
	name, _, _ := strings.Cut(entry, "=")
	return name
}

// goModule is the module path a go_tools entry names: the text before @.
func goModule(entry string) string {
	module, _, _ := strings.Cut(entry, "@")
	return module
}
