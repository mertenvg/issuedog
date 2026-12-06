package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	gogithub "github.com/google/go-github/v92/github"
	"github.com/mertenvg/logr/v2"

	"github.com/mertenvg/issuedog/internal/config"
	"github.com/mertenvg/issuedog/internal/github"
	"github.com/mertenvg/issuedog/internal/state"
)

// This file keeps the installation overrides (SPEC §13): the set each
// reload applies over main's config (reload), the swap to a new set
// (SetOverrides), and a start's restore of the set from the newest
// settings record (settingsRestore, SPEC §8.1).

// settingsFound is a set a start read from issue's settings record.
type settingsFound struct {
	issue int
	set   []config.Override
}

// Overrides returns the installation overrides in force over main's config
// (SPEC §13), in key order, as the interviewer's preamble lists them.
func (d *Daemon) Overrides() []config.Override {
	return slices.Clone(d.overrides)
}

// SetOverrides makes set, in key order, the installation overrides: it
// parses main's config as it last loaded well with them applied, and on
// success swaps the merged config in at once, as a reload would, and keeps
// the set for each reload after. A set that fails, or one with no config
// from main yet, is refused with the reason, changing nothing. A model the
// new config allows gets its labels at the next reload.
func (d *Daemon) SetOverrides(set []config.Override) error {
	if d.configData == nil {
		return errors.New("set overrides: no config has loaded from main yet")
	}
	set = slices.Clone(set)
	slices.SortStableFunc(set, func(a, b config.Override) int { return cmp.Compare(a.Key, b.Key) })
	cfg, err := config.ParseWith(d.configData, set)
	if err != nil {
		return fmt.Errorf("set overrides: %w", err)
	}
	d.overrides = set
	d.useConfig(cfg)
	d.configFollow()
	return nil
}

// useConfig makes cfg the daemon's config, noting a model it allows that
// the config before didn't, whose labels the next reload creates.
func (d *Daemon) useConfig(cfg *config.Config) {
	d.relabel = d.relabel || newModels(d.Config, cfg)
	d.Config = cfg
}

// configFollow sets what follows d.Config: the Applier's IssueTypes and
// step 1's notify list and scopes.
func (d *Daemon) configFollow() {
	d.Step.IssueTypes = d.Config.Types == "issue-types"
	d.Step.Notify = d.Config.Notify
	d.Step.Scopes = d.Config.Scopes
}

// overridesLine is set as a log line names it: "N installation settings
// overrides: key=value (#issue), ...".
func overridesLine(set []config.Override) string {
	parts := make([]string, len(set))
	for i, o := range set {
		parts[i] = fmt.Sprintf("%s=%s (#%d)", o.Key, o.Value, o.Issue)
	}
	noun := "overrides"
	if len(set) == 1 {
		noun = "override"
	}
	return fmt.Sprintf("%d installation settings %s: %s", len(set), noun, strings.Join(parts, ", "))
}

// settingsList records is, a closed issue the start's first poll listed,
// as a candidate for settingsRestore if it has the settings label.
func (d *Daemon) settingsList(is *gogithub.Issue) {
	if d.settingsRestored || !slices.ContainsFunc(is.Labels, func(l *gogithub.Label) bool { return l.GetName() == settingsLabel }) {
		return
	}
	if d.settingsCandidates == nil {
		d.settingsCandidates = map[int]time.Time{}
	}
	d.settingsCandidates[is.GetNumber()] = is.GetClosedAt().Time
}

// settingsComment records c, a comment on issue n that a poll listed, as
// one that may hold n's settings record if it's the App's and carries a
// whole one, till the overrides are restored. One edited since to carry
// none is dropped.
func (d *Daemon) settingsComment(n int, c *gogithub.IssueComment) {
	if d.settingsRestored {
		return
	}
	author := github.Author{Login: c.GetUser().GetLogin(), Type: c.GetUser().GetType()}
	if !slices.ContainsFunc(github.TrustedMarkers(author, c.GetBody(), d.Step.AppSlug), func(m github.Marker) bool {
		_, ok := state.SettingsRecordOf(m)
		return ok
	}) {
		delete(d.settingsRecords, c.GetID())
		return
	}
	if d.settingsRecords == nil {
		d.settingsRecords = map[int64]int{}
	}
	d.settingsRecords[c.GetID()] = n
}

// settingsRestore restores the installation overrides once a start, after
// its first poll: from the closed issues with the settings label it listed,
// newest close first, it reads each and takes the newest settings record
// in the App's clean comments (state.LatestSettingsRecord). The first
// issue with one supplies the set, which SetOverrides applies; one with
// none, or no longer closed with the label, is passed over. So is one
// with no App comment the polls listed with a record (settingsComment),
// such as a refused request, but with no read: the start's first poll
// lists every comment, so its read would find none. It logs what
// it restored, or that it found none. A failed read leaves the rest to the
// next pass. A set SetOverrides refuses, such as one main's config no
// longer takes, is logged and tried again after each reload till it
// takes, with no read; meanwhile main's config applies without it.
func (d *Daemon) settingsRestore(ctx context.Context) {
	a := d.Step.Applier
	if f := d.settingsFound; f != nil {
		d.settingsTake(*f)
		return
	}
	if d.settingsRestored || !d.startPolled {
		return
	}
	ns := slices.SortedFunc(maps.Keys(d.settingsCandidates), func(x, y int) int {
		return cmp.Or(d.settingsCandidates[y].Compare(d.settingsCandidates[x]), cmp.Compare(y, x))
	})
	recorded := map[int]bool{}
	for _, n := range d.settingsRecords {
		recorded[n] = true
	}
	for _, n := range ns {
		if !recorded[n] {
			delete(d.settingsCandidates, n)
			continue
		}
		s, err := a.Client.Snapshot(ctx, a.Owner, a.Repo, n)
		if gone(err) {
			delete(d.settingsCandidates, n)
			continue
		}
		if err != nil {
			logr.Warnf("%s/%s#%d: reading the settings request failed, so the installation settings overrides are restored next pass: %v", a.Owner, a.Repo, n, err)
			return
		}
		dirt, err := a.Dirty(ctx, s, d.Step.Trust)
		if err != nil {
			logr.Warnf("%s/%s#%d: the settings request's dirty content failed, so the installation settings overrides are restored next pass: %v", a.Owner, a.Repo, n, err)
			return
		}
		set, ok := state.LatestSettingsRecord(state.Derive(s, a.AppSlug, dirt.Has))
		if !ok || !s.Closed || !slices.Contains(s.Labels, settingsLabel) {
			delete(d.settingsCandidates, n)
			continue
		}
		d.settingsRestored, d.settingsCandidates, d.settingsRecords = true, nil, nil
		d.settingsTake(settingsFound{issue: n, set: set})
		return
	}
	d.settingsRestored, d.settingsCandidates, d.settingsRecords = true, nil, nil
	logr.Infof("%s/%s: no closed settings request has a settings record, so no installation settings overrides apply", a.Owner, a.Repo)
}

// settingsTake applies f's set, or keeps it for the next pass if
// SetOverrides refuses it.
func (d *Daemon) settingsTake(f settingsFound) {
	a := d.Step.Applier
	if err := d.SetOverrides(f.set); err != nil {
		d.settingsFound = &f
		logr.Errorf("%s/%s#%d: the installation settings overrides its record holds don't apply over main's config, so main's config applies without them, and they're tried again next pass: %v",
			a.Owner, a.Repo, f.issue, err)
		return
	}
	d.settingsFound = nil
	if len(f.set) == 0 {
		logr.Infof("%s/%s#%d: restored its settings record, which holds no installation settings overrides", a.Owner, a.Repo, f.issue)
		return
	}
	logr.Infof("%s/%s#%d: restored %s", a.Owner, a.Repo, f.issue, overridesLine(f.set))
}
