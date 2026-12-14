package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/sglavoie/deps-handler/pkg/config"
	"github.com/sglavoie/deps-handler/pkg/drift"
	"github.com/sglavoie/deps-handler/pkg/policy"
	"github.com/sglavoie/deps-handler/pkg/report"
	"github.com/spf13/cobra"
)

// holdClock is the clock holds expire by; tests replace it.
var holdClock = time.Now

const holdsLocal = `Holds are kept in the local state directory
($XDG_STATE_HOME/deps-handler/holds.json): only runs that share it see
them. The GitHub App and "pr merge" ignore them.`

func newHoldCmd() *cobra.Command {
	var (
		duration string
		reason   string
	)
	c := &cobra.Command{
		Use: "hold ECOSYSTEM:NAME@VERSION",
		Example: `  deps-handler hold npm:typescript@5.8.0 --for 7d --reason "Breaks typechecking"
  deps-handler hold npm:@types/node@22.0.0 --for 36h --reason "Waiting on upstream fix"`,
		Short: "Keep one release of a package from merging in every repository",
		Long: `Keep every Dependabot PR that updates a package to one version from
merging, in every configured repository and whatever version it updates
from, until the hold expires or "unhold" lifts it. A grouped PR is held
when any of its updates is. Held PRs are neither reviewed nor rebased, and
the other updates keep moving. Another version, such as 5.8.1, is not held.

The update is named as "status --by-package" shows it: ecosystem, name and
the exact version updated to. Holding it again replaces its reason and
expiry. --for takes days (7d) or a Go duration (12h, 90m).

` + holdsLocal,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			h, err := parseHoldSpec(args[0])
			if err != nil {
				return usageError{err}
			}
			if strings.TrimSpace(duration) == "" {
				return usageError{errors.New("--for needs a duration, as 7d")}
			}
			d, err := parseHoldDuration(duration)
			if err != nil {
				return usageError{err}
			}
			if h.Reason = strings.TrimSpace(reason); h.Reason == "" {
				return usageError{errors.New("--reason needs a reason, for whoever finds the update held")}
			}
			t := holdClock()
			h.Expires = t.Add(d)
			holds, path, err := loadHolds(t)
			if err != nil {
				return err
			}
			verb := "held"
			if i := slices.IndexFunc(holds, h.Same); i >= 0 {
				holds[i], verb = h, "updated hold on"
			} else {
				holds = append(holds, h)
			}
			if err := saveHolds(path, holds); err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), report.Plain(fmt.Sprintf("%s %s until %s: %s", verb, h, h.Until(), h.Reason)))
			return err
		},
	}
	c.Flags().StringVar(&duration, "for", "", "how long to hold it: 7d, 12h, 90m (required)")
	c.Flags().StringVar(&reason, "reason", "", "why it is held, shown wherever it is (required)")
	return c
}

func newHoldsCmd() *cobra.Command {
	var output *outputFormat
	c := &cobra.Command{
		Use:     "holds",
		Example: "  deps-handler holds\n  deps-handler holds --json",
		Short:   "List the active dependency holds",
		Long: `List the active dependency holds, with their reasons and expiries.
Expired holds are not listed and no longer apply.

` + holdsLocal,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format, err := output.resolve(cmd)
			if err != nil {
				return err
			}
			holds, _, err := loadHolds(holdClock())
			if err != nil {
				return err
			}
			if format == "json" {
				enc := json.NewEncoder(cmd.OutOrStdout())
				enc.SetIndent("", "  ")
				// An object, as verdicts prints, so fields can be added later.
				return enc.Encode(struct {
					Holds []policy.Hold `json:"holds"`
				}{nonNilHolds(holds)})
			}
			if len(holds) == 0 {
				_, err := fmt.Fprintln(cmd.OutOrStdout(), "no active holds")
				return err
			}
			tw := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 0, 2, ' ', 0)
			fmt.Fprintln(tw, "UPDATE\tEXPIRES\tREASON")
			for _, h := range holds {
				// The file may have been edited: nothing in it reaches the
				// terminal as escape sequences.
				fmt.Fprintf(tw, "%s\t%s\t%s\n", report.Plain(h.String()), h.Until(), report.Plain(h.Reason))
			}
			return tw.Flush()
		},
	}
	output = addOutputFlags(c, false)
	return c
}

func newUnholdCmd() *cobra.Command {
	return &cobra.Command{
		Use:     "unhold ECOSYSTEM:NAME@VERSION...",
		Example: "  deps-handler unhold npm:typescript@5.8.0\n  deps-handler unhold npm:typescript@5.8.0 npm:@types/node@22.0.0",
		Short:   "Lift dependency holds now",
		Long: `Lift dependency holds now: the next run judges their PRs under the
normal policy again. Exits 1 if an update named has no active hold.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			holds, path, err := loadHolds(holdClock())
			if err != nil {
				return err
			}
			var lifted []policy.Hold
			for _, a := range args {
				h, err := parseHoldSpec(a)
				if err != nil {
					return usageError{err}
				}
				lifted = append(lifted, h)
			}
			unmatched := 0
			for _, h := range lifted {
				i := slices.IndexFunc(holds, h.Same)
				if i < 0 {
					fmt.Fprintf(cmd.ErrOrStderr(), "deps-handler: no active hold on %s\n", report.Plain(h.String()))
					unmatched++
					continue
				}
				holds = slices.Delete(holds, i, i+1)
				if err := saveHolds(path, holds); err != nil {
					return err
				}
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), "lifted hold on", report.Plain(h.String())); err != nil {
					return err
				}
			}
			if unmatched > 0 {
				return exitError{code: 1}
			}
			return nil
		},
	}
}

// parseHoldSpec reads ecosystem:name@version. The version follows the last
// @, so scoped names such as npm:@types/node@22.0.0 keep theirs.
func parseHoldSpec(spec string) (policy.Hold, error) {
	bad := fmt.Errorf("%q is not an update: want ecosystem:name@version, as npm:typescript@5.8.0", spec)
	eco, rest, ok := strings.Cut(strings.TrimSpace(spec), ":")
	at := strings.LastIndex(rest, "@")
	if !ok || strings.TrimSpace(eco) == "" || at < 1 {
		return policy.Hold{}, bad
	}
	h := policy.Hold{Ecosystem: drift.Ecosystem(eco), Name: strings.TrimSpace(rest[:at]), Version: strings.TrimSpace(rest[at+1:])}
	if h.Name == "" || h.Version == "" || strings.ContainsAny(h.Name+h.Version, " \t\n") {
		return policy.Hold{}, bad
	}
	return h, nil
}

// parseHoldDuration reads 7d as seven days, or a Go duration such as 12h.
func parseHoldDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(s)
	var d time.Duration
	var err error
	if days, ok := strings.CutSuffix(s, "d"); ok {
		var n int
		n, err = strconv.Atoi(days)
		d = time.Duration(n) * 24 * time.Hour
		if n > 365*100 {
			err = errors.New("too long")
		}
	} else {
		d, err = time.ParseDuration(s)
	}
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("--for %q is not a positive duration: want days (7d) or a Go duration (12h, 90m)", s)
	}
	return d, nil
}

// holdsPath is where holds are kept between runs.
func holdsPath(stateDir string) string { return filepath.Join(stateDir, "holds.json") }

// loadHolds reads the holds still active at t, and the file they are kept
// in. A file that cannot be read is an error: running without the holds
// it may list could merge the updates they hold.
func loadHolds(t time.Time) ([]policy.Hold, string, error) {
	stateDir, err := config.StateDir()
	if err != nil {
		return nil, "", err
	}
	path := holdsPath(stateDir)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, path, nil
	}
	if err != nil {
		return nil, path, err
	}
	var doc struct {
		Holds []policy.Hold `json:"holds"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, path, fmt.Errorf("read holds: %s: %w (fix or remove it; unhold cannot while it is unreadable)", path, err)
	}
	return slices.DeleteFunc(doc.Holds, func(h policy.Hold) bool { return !t.Before(h.Expires) }), path, nil
}

// saveHolds replaces the holds kept at path. The file is swapped whole, so
// a run reading it never sees half of it.
// shortcut: two hold commands at once can lose one's change; lock the file
// if holds get scripted concurrently.
func saveHolds(path string, holds []policy.Hold) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(struct {
		Holds []policy.Hold `json:"holds"`
	}{nonNilHolds(holds)}, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".holds-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(append(data, '\n')); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func nonNilHolds(h []policy.Hold) []policy.Hold {
	if h == nil {
		return []policy.Hold{}
	}
	return h
}
