package cmd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/dymmer-code/dym/internal/plugin"
	"github.com/spf13/cobra"
)

func (d Dependencies) pluginLocations() plugin.Locations {
	if d.Plugins != nil {
		return *d.Plugins
	}
	return plugin.DefaultLocations()
}

func (d Dependencies) visudo() func(string) error {
	if d.Visudo != nil {
		return d.Visudo
	}
	return func(path string) error {
		out, err := exec.Command("visudo", "-cf", path).CombinedOutput()
		if err != nil {
			return fmt.Errorf("visudo does not accept it: %s", strings.TrimSpace(string(out)))
		}
		return nil
	}
}

func (d Dependencies) environ() []string {
	if d.Environ != nil {
		return d.Environ()
	}
	return os.Environ()
}

// builtinOnly are names that cobra adds by itself when it runs; a plugin cannot take them either.
var builtinOnly = map[string]bool{"help": true, "completion": true, "__complete": true, "__completeNoDesc": true}

// RunPlugin runs `dym <name> ...` when <name> is a plugin: the program dym-<name> found in the directories of plugins,
// never in the PATH. It says whether it took the command. A command of dym itself is never taken, so a plugin cannot
// stand in for one; a name that is not a plugin is left to the command line to refuse, as unknown. When it takes the
// command and runs the plugin it does not return, because the plugin replaces this process.
//
// The plugin gets the secret of the profile of the host in DYMMER_TOKEN, so that it never reads or keeps it. A secret
// that is there and is not safe stops the command before anything runs.
func RunPlugin(deps Dependencies, args []string) (bool, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") || builtinOnly[args[0]] {
		return false, nil
	}
	if c, _, err := NewRootCommand(deps).Find(args); err == nil && c.Name() != "dym" {
		return false, nil
	}
	locations := deps.pluginLocations()
	found, err := locations.Find(args[0])
	if errors.Is(err, plugin.ErrNotFound) || !plugin.ValidName(args[0]) {
		return false, nil
	}
	if err != nil {
		return true, fmt.Errorf("refusing to run the plugin %s: %w", args[0], err)
	}

	// Only a plugin that works with a profile is given a secret, and only that profile's.
	secret := ""
	if kind, ok := plugin.SecretKinds[found.Name]; ok {
		var err error
		secret, err = locations.Secret(kind)
		if err != nil && !errors.Is(err, plugin.ErrNoSecret) {
			return true, fmt.Errorf("the secret of the profile cannot be used, no plugin was run: %w", err)
		}
	}
	self, _ := os.Executable()
	run := deps.ExecPlugin
	if run == nil {
		run = plugin.Exec
	}
	env := plugin.Env(deps.environ(), found.Name, self, secret)
	return true, run(found.Path, append([]string{found.Path}, args[1:]...), env)
}

func newPluginCommand(deps Dependencies) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plugin",
		Short: "List, install and remove plugins of dym",
		Long: "A plugin is a program called dym-<name> that gives `dym <name> ...` its own commands. It is looked for only in\n" +
			"the directories of plugins (/usr/local/libexec/dym; for a user also ~/.local/libexec/dym), never in the PATH, and\n" +
			"it is not run unless nobody but its owner and root could have written it.\n\n" +
			"Whoever can write in the directory of plugins installs and removes them: root for the whole host, a user for\n" +
			"their own. Dymmer never installs anything on a host: it only sees what the daemon announces.",
	}
	cmd.AddCommand(newPluginListCommand(deps), newPluginInstallCommand(deps), newPluginRemoveCommand(deps))
	return cmd
}

func newPluginListCommand(deps Dependencies) *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List the plugins that can be run",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			locations := deps.pluginLocations()
			plugins := locations.List()
			if len(plugins) == 0 {
				fmt.Fprintln(deps.Out, "No plugins installed.")
				return nil
			}
			tw := newTabWriter(deps.Out)
			fmt.Fprintln(tw, "NAME\tVERSION\tDIRECTORY\tSTATUS")
			for _, p := range plugins {
				version := "-"
				if record, ok := locations.Installed(p.Name); ok {
					version = record.Version
				}
				status := "ok"
				if _, err := locations.Find(p.Name); err != nil {
					status = "refused: " + err.Error()
				}
				fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", p.Name, version, p.Dir, status)
			}
			return tw.Flush()
		},
	}
}

func newPluginInstallCommand(deps Dependencies) *cobra.Command {
	var yes, dryRun bool
	cmd := &cobra.Command{
		Use:   "install <directory|file.tar.gz>",
		Short: "Install a plugin from a package",
		Long: "Install a plugin from a package: a directory, or a .tar.gz, with a plugin.yaml (name, version, program and,\n" +
			"optionally, a fragment for daemon.d and lines for sudoers). It shows the files, the actions and the lines of\n" +
			"sudoers that change, and asks before it does anything. A package is checked as a whole first: nothing is left\n" +
			"half installed.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			locations := deps.pluginLocations()
			plan, done, err := locations.Prepare(args[0])
			if err != nil {
				return err
			}
			defer done()

			describePlan(deps, plan)
			if dryRun {
				return nil
			}
			if err := confirmChange(deps, yes, "Install it? [y/N]: ", "installation cancelled"); err != nil {
				return err
			}
			if err := locations.Install(plan, deps.visudo()); err != nil {
				return err
			}
			fmt.Fprintf(deps.Out, "Installed %s %s.\n", plan.Manifest.Name, plan.Manifest.Version)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "only show what would change")
	return cmd
}

func newPluginRemoveCommand(deps Dependencies) *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "remove <name>",
		Short: "Remove a plugin that `dym plugin install` installed",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			locations := deps.pluginLocations()
			removal, err := locations.PrepareRemoval(args[0])
			if err != nil {
				return err
			}
			fmt.Fprintf(deps.Out, "Remove %s %s\n\nFiles:\n", removal.Name, removal.Version)
			for _, file := range removal.Files {
				fmt.Fprintf(deps.Out, "  %s\n", file)
			}
			if len(removal.Files) == 0 {
				fmt.Fprintln(deps.Out, "  (none: they are already gone)")
			}
			if err := confirmChange(deps, yes, "Remove it? [y/N]: ", "removal cancelled"); err != nil {
				return err
			}
			if err := locations.Remove(removal); err != nil {
				return err
			}
			fmt.Fprintf(deps.Out, "Removed %s.\n", removal.Name)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "do not ask for confirmation")
	return cmd
}

// confirmChange asks before a change, and refuses to change in a session where nobody can answer.
func confirmChange(deps Dependencies, yes bool, prompt, cancelled string) error {
	if yes {
		return nil
	}
	if !deps.IsTerminal() {
		return errors.New("refusing to change anything without confirmation in a non-interactive session; use --yes")
	}
	ok, err := deps.Confirm(prompt)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New(cancelled)
	}
	return nil
}

func describePlan(deps Dependencies, p plugin.Plan) {
	out := deps.Out
	replaces := ""
	if p.Previous != "" {
		replaces = " (replaces " + p.Previous + ")"
	}
	fmt.Fprintf(out, "Install %s %s%s\n\nFiles:\n", p.Manifest.Name, p.Manifest.Version, replaces)
	for _, file := range p.Files() {
		fmt.Fprintf(out, "  %s\n", file)
	}
	if len(p.Actions)+len(p.Services)+len(p.Logs) > 0 {
		fmt.Fprintln(out, "\nThe daemon will allow:")
		if len(p.Actions) > 0 {
			line := "  actions: " + strings.Join(p.Actions, ", ")
			if len(p.Privileged) > 0 {
				line += " (privileged: " + strings.Join(p.Privileged, ", ") + ")"
			}
			fmt.Fprintln(out, line)
		}
		if len(p.Services) > 0 {
			fmt.Fprintln(out, "  services: "+strings.Join(p.Services, ", "))
		}
		if len(p.Logs) > 0 {
			fmt.Fprintln(out, "  logs: "+strings.Join(p.Logs, ", "))
		}
	}
	if len(p.SudoersLines) > 0 {
		fmt.Fprintln(out, "\nRules for sudoers:")
		for _, line := range p.SudoersLines {
			fmt.Fprintf(out, "  %s\n", line)
		}
	}
	fmt.Fprintln(out)
}
