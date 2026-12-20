// Package imageconf is the image's configuration: the extra tools the image
// carries for the served repo's verify commands and runs (docs/running.md,
// Extra tools in the image). It is apart from internal/config, which is the
// daemon's: the daemon reads none of it, and the image build reads it once
// from the checkout the image is built from.
package imageconf

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

const (
	// Path is the tracked file at the checkout's root.
	Path = "image.conf.yaml"
	// LocalPath is the host's override beside it, kept out of git.
	LocalPath = "local.conf.yaml"
	// AptLine and GoLine are the settings file's lines, the third layer.
	AptLine = "IMAGE_APT_PACKAGES"
	GoLine  = "IMAGE_GO_TOOLS"
)

// Lists is one layer's tools, or the merged tools of all of them.
type Lists struct {
	// AptPackages is Debian packages, each a name with an optional
	// =version.
	AptPackages []string `yaml:"apt_packages"`
	// GoTools is Go tools, each as module@version.
	GoTools []string `yaml:"go_tools"`
}

// Load is the merged tools of the checkout at dir: Path, then LocalPath,
// each missing file adding nothing, then the settings file's lines apt and
// goTools.
func Load(dir, apt, goTools string) (Lists, error) {
	image, err := read(dir, Path)
	if err != nil {
		return Lists{}, err
	}
	local, err := read(dir, LocalPath)
	if err != nil {
		return Lists{}, err
	}
	settings, err := Settings(apt, goTools)
	if err != nil {
		return Lists{}, err
	}
	return Merge(image, local, settings), nil
}

// read parses the file name under dir; a missing file names no tools.
func read(dir, name string) (Lists, error) {
	data, err := os.ReadFile(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return Lists{}, nil
	}
	if err != nil {
		return Lists{}, err
	}
	return Parse(name, data)
}

// Parse decodes a file's bytes, which name is the file in an error: the two
// keys, each optional, and nothing else. Empty bytes name no tools.
func Parse(name string, data []byte) (Lists, error) {
	var l Lists
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&l); err != nil && !errors.Is(err, io.EOF) {
		return Lists{}, fmt.Errorf("parse %s: %w", name, err)
	}
	switch err := dec.Decode(&yaml.Node{}); {
	case err == nil:
		return Lists{}, fmt.Errorf("parse %s: more than one YAML document", name)
	case !errors.Is(err, io.EOF):
		return Lists{}, fmt.Errorf("parse %s: %w", name, err)
	}
	if err := checkApt("apt_packages", l.AptPackages); err != nil {
		return Lists{}, fmt.Errorf("%s: %w", name, err)
	}
	if err := checkGo("go_tools", l.GoTools); err != nil {
		return Lists{}, fmt.Errorf("%s: %w", name, err)
	}
	return l, nil
}

// Settings is the layer the settings file's two lines make, each split on
// spaces and checked by the same rules as a file's lists, an error naming
// the line.
func Settings(apt, goTools string) (Lists, error) {
	l := Lists{AptPackages: strings.Fields(apt), GoTools: strings.Fields(goTools)}
	if err := checkApt(AptLine, l.AptPackages); err != nil {
		return Lists{}, err
	}
	if err := checkGo(GoLine, l.GoTools); err != nil {
		return Lists{}, err
	}
	return l, nil
}

// Merge merges each list from the layers in order.
func Merge(layers ...Lists) Lists {
	var apt, goTools [][]string
	for _, l := range layers {
		apt = append(apt, l.AptPackages)
		goTools = append(goTools, l.GoTools)
	}
	return Lists{
		AptPackages: merge(aptName, apt...),
		GoTools:     merge(goModule, goTools...),
	}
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

// checkApt refuses an entry that is empty or holds whitespace. list names
// the key or line in the error.
func checkApt(list string, entries []string) error {
	for _, e := range entries {
		if err := checkEntry(list, e); err != nil {
			return err
		}
	}
	return nil
}

// checkGo refuses an entry checkApt refuses, and one that isn't
// module@version with both sides non-empty.
func checkGo(list string, entries []string) error {
	for _, e := range entries {
		if err := checkEntry(list, e); err != nil {
			return err
		}
		module, version, ok := strings.Cut(e, "@")
		if !ok || module == "" || version == "" || strings.Contains(version, "@") {
			return fmt.Errorf("%s has %q, which is not module@version", list, e)
		}
	}
	return nil
}

func checkEntry(list, e string) error {
	if e == "" || strings.ContainsFunc(e, unicode.IsSpace) {
		return fmt.Errorf("%s has %q, which is empty or holds whitespace", list, e)
	}
	return nil
}
