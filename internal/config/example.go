package config

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

var (
	sectionLine = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9]*):`)
	keyLine     = regexp.MustCompile(`^\s+(#\s*)?([A-Za-z][A-Za-z0-9]*):`)
)

// Update is omegacd config example (Q396): old, an omegacd.yaml, with every key it lacks added as a commented line
// with its default and what it does, so the file changes nothing until one is uncommented; under a "# new in VERSION"
// line, where old had others. Empty, old becomes the whole example. values (variable → value, as an env file or
// install.sh gives them) are set, uncommented, in the sections named in only (all when none), replacing the key's
// line where there is one; defaults likewise, but only where the key has no uncommented line (an install's own
// defaults, such as the .deb's folders, or a webhook secret made once); the rest of old stays as it was. It also says, never with a value, which key it set from
// what, and which values it left out.
func Update(old []byte, values, defaults map[string]string, only []string, version string) ([]byte, []string) {
	lines := strings.Split(strings.TrimRight(string(old), "\n"), "\n")
	fresh := strings.TrimSpace(string(old)) == ""
	if fresh {
		lines = []string{
			"# OmegaCD's settings (README → Configuration), as omegacd config example " + version + " wrote them. Each process",
			"# reads its own section; the environment variable in a key's comment wins over the file. A commented key is unset:",
			"# uncomment it to set it. Secrets may be here: keep the file its owner's alone (0600), or its group's too (0640).",
		}
	}
	var report []string
	used := map[string]bool{}
	type block struct{ start, end int } // a section's lines in old, end past its last
	blocks := map[string]*block{}
	var cur *block
	for i, l := range lines {
		if m := sectionLine.FindStringSubmatch(l); m != nil {
			cur = nil
			if blocks[m[1]] == nil { // a section there twice is the check's to refuse
				cur = &block{i, i + 1}
				blocks[m[1]] = cur
			}
		} else if cur != nil && strings.TrimSpace(l) != "" && !strings.HasPrefix(l, "#") {
			cur.end = i + 1
		}
	}
	inserts := map[int][]string{} // after line i, these
	var tail []string
	for _, sec := range Sections {
		apply := len(only) == 0 || slices.Contains(only, sec.Name)
		b, has := blocks[sec.Name]
		present := map[string]int{} // key → its line, an uncommented one before a commented one
		if has {
			for i := b.start + 1; i < b.end; i++ {
				if m := keyLine.FindStringSubmatch(lines[i]); m != nil {
					if j, seen := present[m[2]]; !seen || (m[1] == "" && commented(lines[j])) {
						present[m[2]] = i
					}
				}
			}
		}
		var add []string
		for _, s := range sec.Settings {
			i, there := present[s.Key]
			v, set := values[s.Env]
			set = set && !s.Entries // the file's alone
			if d, ok := defaults[s.Env]; ok && apply && !set {
				used[s.Env] = true
				v, set = d, !there || commented(lines[i])
			}
			set = set && apply
			if set {
				used[s.Env] = true
				report = append(report, fmt.Sprintf("%s.%s from %s", sec.Name, s.Key, s.Env))
			}
			switch {
			case there && set:
				lines[i] = line(s, v, true)
			case there:
			case set:
				add = append(add, line(s, v, true))
			default:
				add = append(add, line(s, "", false))
			}
		}
		if !has {
			if !fresh {
				tail = append(tail, "", "# new in "+version)
			}
			tail = append(tail, "", sec.Name+": # "+sec.Process)
			tail = append(tail, add...)
		} else if len(add) > 0 {
			inserts[b.end-1] = append([]string{"  # new in " + version}, add...)
		}
	}
	var out strings.Builder
	for i, l := range lines {
		out.WriteString(l + "\n")
		for _, a := range inserts[i] {
			out.WriteString(a + "\n")
		}
	}
	for _, l := range tail {
		out.WriteString(l + "\n")
	}
	all := maps.Clone(values)
	maps.Copy(all, defaults)
	for _, k := range slices.Sorted(maps.Keys(all)) {
		if !used[k] {
			report = append(report, fmt.Sprintf("%s left out: not a setting of %s", k, named(only)))
		}
	}
	return []byte(out.String()), report
}

func commented(l string) bool { return strings.HasPrefix(strings.TrimSpace(l), "#") }

func named(only []string) string {
	if len(only) == 0 {
		return "omegacd.yaml"
	}
	return strings.Join(only, ", ")
}

// line is s's line in the file: set to v, or commented with its default.
func line(s Setting, v string, set bool) string {
	help := s.Help
	if s.Default == "" && s.Unset != "" {
		help += "; unset: " + s.Unset
	}
	if set {
		return fmt.Sprintf("  %s: %s # %s (%s)", s.Key, quote(v), help, s.Variable())
	}
	if s.Default == "" {
		return fmt.Sprintf("  # %s: # %s (%s)", s.Key, help, s.Variable())
	}
	return fmt.Sprintf("  # %s: %s # %s (%s)", s.Key, quote(s.Default), help, s.Variable())
}

// quote is v as a YAML scalar whose text reads back as v: as it is where it does, as the file's values are read.
func quote(v string) string {
	var n yaml.Node
	if yaml.Unmarshal([]byte("k: "+v), &n) == nil && len(n.Content) == 1 && len(n.Content[0].Content) == 2 &&
		n.Content[0].Content[1].Kind == yaml.ScalarNode && n.Content[0].Content[1].Value == v {
		return v
	}
	b, _ := yaml.Marshal(v) // a string always marshals
	return strings.TrimSuffix(string(b), "\n")
}

// Markdown is README → Configuration's tables (Q396): a test keeps the README's the same.
func Markdown() string {
	var b strings.Builder
	for i, sec := range Sections {
		if i > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "`%s:` %s\n\n| Key | Environment | Default | |\n| --- | --- | --- | --- |\n", sec.Name, sec.Process)
		for _, s := range sec.Settings {
			def := "*" + cmp.Or(s.Unset, "none") + "*"
			if s.Default != "" {
				def = "`" + s.Default + "`"
			}
			help := s.Help
			if s.Secret {
				help += " (a secret)"
			}
			fmt.Fprintf(&b, "| `%s` | `%s` | %s | %s |\n", s.Key, s.Variable(), def, strings.ReplaceAll(help, "|", `\|`))
		}
	}
	return b.String()
}
