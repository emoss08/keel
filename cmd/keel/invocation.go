package main

import (
	"slices"
	"strings"

	"github.com/emoss08/keel/keelcli"
)

// allCommands are the commands -all runs against every database of the project.
var allCommands = []string{"up", "migrate status", "seed status", "seed plan", "seed check", "verify"}

// groups are the commands whose second word names a subcommand.
var groups = []string{"migrate", "seed", "template", "skill", "analytics"}

// standalone are the commands that never read the project: they need no database, and gen must
// run while the project's schema manifest is missing or stale.
var standalone = []string{"gen", "skill", "analytics", "version"}

// invocation is the command line as keel reads it before keelcli does: the project flags, which
// choose the project and its database, taken out of the arguments keelcli parses.
type invocation struct {
	// project is -project: the project file, or the directory holding it.
	project string
	// db is -db: the database to run against.
	db string
	// all is -all on a command of allCommands.
	all bool
	// flags reports a flag-mode connection flag (-dsn, -dir), which turns project discovery off.
	flags bool
	// json is -json, for the headers -all writes between databases.
	json bool
	// command is the command's name: its first word, and its second when that is a subcommand.
	command string
	// args are the arguments keelcli parses: every argument but the project flags.
	args []string
}

// scan reads the project flags out of args. Like keelcli, it accepts them before or after the
// command and stops at "--"; -all is taken only on the commands that run against every database,
// so migrate lint -all keeps its own meaning.
func scan(args []string) (invocation, error) {
	inv := invocation{args: make([]string, 0, len(args))}
	var positional, allAt []int
	all := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			inv.args = append(inv.args, args[i:]...)
			break
		}
		if len(arg) < 2 || arg[0] != '-' {
			positional = append(positional, len(inv.args))
			inv.args = append(inv.args, arg)
			continue
		}
		name, val, hasVal := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		switch name {
		case "project", "db":
			if !hasVal {
				if i+1 == len(args) {
					return invocation{}, keelcli.Usagef("keel: flag needs an argument: -%s", name)
				}
				i++
				val = args[i]
			}
			if name == "project" {
				inv.project = val
			} else {
				inv.db = val
			}
			continue
		case "all":
			allAt = append(allAt, len(inv.args))
			all = !hasVal || val != "false"
		case "dsn", "dir":
			inv.flags = true
		case "json":
			inv.json = !hasVal || val != "false"
		}
		inv.args = append(inv.args, arg)
	}
	if len(positional) > 0 {
		at := positional[0]
		inv.command = inv.args[at]
		if slices.Contains(groups, inv.command) && slices.Contains(positional, at+1) {
			inv.command += " " + inv.args[at+1]
		}
	}
	if len(allAt) > 0 && slices.Contains(allCommands, inv.command) {
		inv.all = all
		for _, at := range slices.Backward(allAt) {
			inv.args = slices.Delete(inv.args, at, at+1)
		}
	}
	return inv, nil
}

// group is the command's first word.
func (inv invocation) group() string {
	g, _, _ := strings.Cut(inv.command, " ")
	return g
}
