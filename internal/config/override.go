package config

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Override is one installation override (SPEC §13): a dotted key, such as
// stages.model.planner, and its value as one line of YAML, such as opus, 20m
// or [a, b]. Issue, By and At record the settings issue that set it, who
// approved it and when; only Key and Value change the config. The JSON
// names are the settings record's (SPEC §5).
type Override struct {
	Key   string    `json:"key"`
	Value string    `json:"value"`
	Issue int       `json:"issue"`
	By    string    `json:"by"`
	At    time.Time `json:"at"`
}

// Change sets Key to Value, or with Reset drops Key's override. The JSON
// names are the settings draft's (SPEC §5).
type Change struct {
	Key   string `json:"key"`
	Value string `json:"value,omitempty"`
	Reset bool   `json:"reset,omitempty"`
}

// protectedKeys are the keys no override may set: they decide who is
// trusted, what runs and what reaches the network, so only main's file sets
// them (SPEC §6.3).
var protectedKeys = []string{
	"types",
	"notify",
	"verify.commands",
	"verify.story_commands",
	"verify.config_paths",
	"verify.binary_allow",
	"verify.protected_paths",
	"escalate",
	"network",
	"usage_limit",
	"cross_repo",
}

// ProtectedKeys returns the keys that no override may set, nor any key
// under them.
func ProtectedKeys() []string {
	return slices.Clone(protectedKeys)
}

var keyPattern = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*$`)

// ValidKey checks that key is segments of lowercase letters, digits and
// underscores joined by dots.
func ValidKey(key string) error {
	if !keyPattern.MatchString(key) {
		return fmt.Errorf("key %q is not segments of lowercase letters, digits and underscores joined by dots", key)
	}
	return nil
}

// Protected reports whether key is a protected key, is under one, or holds
// one, as verify does verify.commands, since an override of it could set
// the protected key inside its value.
func Protected(key string) bool {
	for _, p := range protectedKeys {
		if key == p || strings.HasPrefix(key, p+".") || strings.HasPrefix(p, key+".") {
			return true
		}
	}
	return false
}

// ParseWith parses data as Parse does, then applies the overrides over it in
// order, each by the file's own rules: an unknown key or a value of the wrong
// type is an error naming the override's key, and a list replaces the list
// whole. The result is validated as Parse validates; a failure names the
// first override after which validation fails.
func ParseWith(data []byte, overrides []Override) (*Config, error) {
	c := Defaults()
	if err := decode(data, c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", Path, err)
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("validate %s: %w", Path, err)
	}
	if len(overrides) == 0 {
		return c, nil
	}
	first := ""
	for _, o := range overrides {
		if err := c.apply(o); err != nil {
			return nil, fmt.Errorf("override %s: %w", o.Key, err)
		}
		// Overrides may pass through an invalid config on the way to a
		// valid one, so only the result counts; the first failure names
		// the key that broke it.
		if first == "" && c.validate() != nil {
			first = o.Key
		}
	}
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("override %s: validate: %w", first, err)
	}
	return c, nil
}

// apply decodes o's value into c under o's key.
func (c *Config) apply(o Override) error {
	if err := ValidKey(o.Key); err != nil {
		return err
	}
	if Protected(o.Key) {
		return fmt.Errorf("protected key: only %s on main sets it", Path)
	}
	if strings.TrimSpace(o.Value) == "" || strings.ContainsAny(o.Value, "\r\n") {
		return errors.New("value is not one nonempty line of YAML")
	}
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(o.Value), &doc); err != nil {
		return fmt.Errorf("value: %w", err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return errors.New("value is not one YAML value")
	}
	v := doc.Content[0]
	segs := strings.Split(o.Key, ".")
	for i := len(segs) - 1; i >= 0; i-- {
		v = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Style: yaml.FlowStyle, Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: segs[i]}, v,
		}}
	}
	// Node.Decode drops KnownFields, so the mapping goes through a decoder,
	// on one line, as the value is.
	b, err := yaml.Marshal(v)
	if err != nil {
		return fmt.Errorf("value: %w", err)
	}
	return decode(b, c)
}

// Merge applies changes to current, in order: a change replaces the
// override with its key, or appends one, and a reset drops it. A replaced or
// added override has only Key and Value; the caller records the rest. The
// result is sorted by key, and current is left as it was.
func Merge(current []Override, changes []Change) []Override {
	out := slices.Clone(current)
	for _, ch := range changes {
		i := slices.IndexFunc(out, func(o Override) bool { return o.Key == ch.Key })
		switch {
		case ch.Reset && i >= 0:
			out = slices.Delete(out, i, i+1)
		case ch.Reset:
		case i >= 0:
			out[i] = Override{Key: ch.Key, Value: ch.Value}
		default:
			out = append(out, Override{Key: ch.Key, Value: ch.Value})
		}
	}
	slices.SortStableFunc(out, func(a, b Override) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

// decode decodes data, one YAML document at most, over c, refusing unknown
// keys.
func decode(data []byte, c *Config) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	switch err := dec.Decode(&yaml.Node{}); {
	case err == nil:
		return errors.New("more than one YAML document")
	case !errors.Is(err, io.EOF):
		return err
	}
	return nil
}
