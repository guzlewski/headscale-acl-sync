// Package policy sets the groups of a Headscale policy written in HuJSON.
package policy

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/tailscale/hujson"
)

// validGroupName limits group names to characters that need no escaping anywhere.
var validGroupName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func ValidGroupName(name string) bool {
	return validGroupName.MatchString(name)
}

type Change struct {
	Group    string
	From, To []string
}

// SetGroups empties the groups missing from groups (fail closed). It rewrites only the
// member lists that change, keeping the rest of the policy byte for byte.
func SetGroups(policy string, groups map[string][]string) (string, []Change, error) {
	doc, err := hujson.Parse([]byte(policy))
	if err != nil {
		return "", nil, fmt.Errorf("parsing the policy (is one loaded?): %w", err)
	}
	root, ok := doc.Value.(*hujson.Object)
	if !ok {
		return "", nil, errors.New("the policy is not a JSON object")
	}
	section, err := groupsSection(root)
	if err != nil {
		return "", nil, err
	}
	current, err := currentGroups(section)
	if err != nil {
		return "", nil, err
	}
	changes := diff(current, groups)
	if len(changes) == 0 {
		return policy, nil, nil
	}

	if section == nil {
		section = &hujson.Object{}
		root.Members = append(root.Members, hujson.ObjectMember{
			Name:  hujson.Value{Value: hujson.String("groups")},
			Value: hujson.Value{Value: section},
		})
	}
	formatAll := len(section.Members) == 0 // no group to copy the layout from
	for _, change := range changes {
		setGroup(section, change.Group, change.To)
	}
	if formatAll {
		doc.Format()
	}
	return doc.String(), changes, nil
}

func groupsSection(root *hujson.Object) (*hujson.Object, error) {
	var section *hujson.Object
	for _, entry := range root.Members {
		switch k := key(entry); {
		case k == "groups" && section != nil:
			return nil, errors.New(`the policy has more than one "groups" key`)
		case k == "groups":
			obj, ok := entry.Value.Value.(*hujson.Object)
			if !ok {
				return nil, errors.New(`"groups" in the policy is not an object`)
			}
			section = obj
		case strings.EqualFold(k, "groups"):
			// Headscale reads keys case-insensitively; one spelling keeps edits unambiguous.
			return nil, fmt.Errorf(`the policy has the key %q; rename it to "groups"`, k)
		}
	}
	return section, nil
}

func currentGroups(section *hujson.Object) (map[string][]string, error) {
	groups := map[string][]string{}
	if section == nil {
		return groups, nil
	}
	for _, entry := range section.Members {
		group := key(entry)
		if _, ok := groups[group]; ok {
			return nil, fmt.Errorf("the policy has the group %q more than once", group)
		}
		list, ok := entry.Value.Value.(*hujson.Array)
		if !ok {
			return nil, fmt.Errorf("the policy group %q is not a list", group)
		}
		users := []string{}
		for _, element := range list.Elements {
			user, ok := element.Value.(hujson.Literal)
			if !ok || user.Kind() != '"' {
				return nil, fmt.Errorf("the policy group %q has a member that is not a string", group)
			}
			users = append(users, user.String())
		}
		groups[group] = users
	}
	return groups, nil
}

func diff(current, wanted map[string][]string) []Change {
	all := maps.Clone(current)
	maps.Copy(all, wanted)
	var changes []Change
	for _, group := range slices.Sorted(maps.Keys(all)) {
		from, exists := current[group]
		to := append([]string{}, wanted[group]...)
		slices.Sort(to)
		if exists && slices.Equal(slices.Sorted(slices.Values(from)), to) {
			continue
		}
		changes = append(changes, Change{Group: group, From: from, To: to})
	}
	return changes
}

func setGroup(section *hujson.Object, group string, users []string) {
	list := &hujson.Array{}
	for i, user := range users {
		element := hujson.Value{Value: hujson.String(user)}
		if i > 0 {
			element.BeforeExtra = hujson.Extra(" ")
		}
		list.Elements = append(list.Elements, element)
	}

	for i := range section.Members {
		if key(section.Members[i]) == group {
			section.Members[i].Value.Value = list // keeps the comments around the list
			return
		}
	}
	appendEntry(section, hujson.ObjectMember{
		Name:  hujson.Value{Value: hujson.String(group)},
		Value: hujson.Value{BeforeExtra: hujson.Extra(" "), Value: list},
	})
}

func appendEntry(obj *hujson.Object, entry hujson.ObjectMember) {
	if len(obj.Members) == 0 {
		obj.Members = append(obj.Members, entry)
		return
	}
	last := &obj.Members[len(obj.Members)-1]

	indent := hujson.Extra(" ")
	if i := lastLineBreak(last.Name.BeforeExtra); i >= 0 {
		// The line break and indentation only, without a comment before the last key.
		line := last.Name.BeforeExtra[i:]
		indent = slices.Clone(line[:len(line)-len(bytes.TrimLeft(line, "\r\n\t "))])
	}
	// obj.AfterExtra holds what follows the last entry up to "}": a comment on the last
	// entry's line stays there, the line break before "}" stays at the end.
	tail := obj.AfterExtra
	if i := lastLineBreak(tail); i >= 0 {
		entry.Name.BeforeExtra = append(slices.Clip(tail[:i]), indent...)
		obj.AfterExtra = tail[i:]
	} else {
		entry.Name.BeforeExtra = indent
	}
	if hasTrailingComma := last.Value.AfterExtra != nil; hasTrailingComma {
		entry.Value.AfterExtra = hujson.Extra{}
	}
	obj.Members = append(obj.Members, entry)
}

func lastLineBreak(b []byte) int {
	i := bytes.LastIndexByte(b, '\n')
	if i > 0 && b[i-1] == '\r' {
		i--
	}
	return i
}

func key(entry hujson.ObjectMember) string {
	return entry.Name.Value.(hujson.Literal).String()
}
