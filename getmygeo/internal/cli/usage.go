package cli

import (
	"fmt"
	"io"
	"sort"
	"strings"

	"getmygeo/internal/protocol/wireframe"
)

// buildUsage returns the block printed by "getmygeo <tag> --help".
//
// The block has three parts: a one-line usage summary derived from
// the payload fields, the command's help text, and a per-argument
// description when any field carries a help tag. Commands with no
// arguments get only the first two lines, which keeps the output
// for trivial commands (meta.version, daemon.stats) small.
func buildUsage(ci wireframe.CommandInfo) string {
	var b strings.Builder

	fmt.Fprintf(&b, "Usage: getmygeo %s", ci.Tag)

	// Summary line: flags and positionals in declaration order.
	for _, f := range ci.Payload {
		if f.Skip {
			continue
		}
		if f.Positional {
			name := strings.ToLower(f.Name)
			if f.Required {
				fmt.Fprintf(&b, " <%s>", name)
			} else {
				fmt.Fprintf(&b, " [%s]", name)
			}
			continue
		}
		if f.CLIName == "" {
			continue
		}
		// The first spelling is used for the summary; aliases are
		// listed in the detailed section below.
		name := strings.Split(f.CLIName, ",")[0]
		if f.Type == "bool" {
			fmt.Fprintf(&b, " [%s]", name)
		} else if f.Required {
			fmt.Fprintf(&b, " %s %s", name, strings.ToUpper(f.Name))
		} else {
			fmt.Fprintf(&b, " [%s %s]", name, strings.ToUpper(f.Name))
		}
	}
	b.WriteString("\n")

	if ci.Help != "" {
		b.WriteString("\n")
		b.WriteString(ci.Help)
		b.WriteString("\n")
	}

	// Detailed section, present only if any field has a help tag.
	hasDetails := false
	for _, f := range ci.Payload {
		if f.Skip || f.Help == "" {
			continue
		}
		if !hasDetails {
			b.WriteString("\nArguments:\n")
			hasDetails = true
		}
		switch {
		case f.Positional:
			fmt.Fprintf(&b, "  %-24s %s\n",
				strings.ToLower(f.Name), f.Help)
		case f.CLIName != "":
			fmt.Fprintf(&b, "  %-24s %s\n",
				strings.ReplaceAll(f.CLIName, ",", ", "), f.Help)
		}
	}

	return b.String()
}

// PrintUsage writes a top-level listing of every registered command,
// grouped by namespace.
//
// Commands are grouped by the substring before the first dot:
// "meta.version" and "meta.methods" both fall under "meta". This
// mirrors how a human reads the tag list, and it scales without
// needing a second registry of group names.
func (r *Registry) PrintUsage(w io.Writer) {
	fmt.Fprintln(w, "Usage: getmygeo <command> [args...]")
	fmt.Fprintln(w)

	byNS := make(map[string][]wireframe.CommandInfo)
	for _, cmd := range r.commands {
		ns := "misc"
		if dot := strings.Index(cmd.Info.Tag, "."); dot > 0 {
			ns = cmd.Info.Tag[:dot]
		}
		byNS[ns] = append(byNS[ns], cmd.Info)
	}

	namespaces := make([]string, 0, len(byNS))
	for ns := range byNS {
		namespaces = append(namespaces, ns)
	}
	sort.Strings(namespaces)

	for _, ns := range namespaces {
		fmt.Fprintf(w, "%s:\n", ns)
		group := byNS[ns]
		sort.Slice(group, func(i, j int) bool {
			return group[i].Tag < group[j].Tag
		})
		for _, ci := range group {
			fmt.Fprintf(w, "  %-24s %s\n", ci.Tag, ci.Help)
		}
		fmt.Fprintln(w)
	}

	fmt.Fprintln(w, "Run 'getmygeo <command> --help' for details on one command.")
}