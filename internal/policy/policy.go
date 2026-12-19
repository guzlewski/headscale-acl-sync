// Package policy sets the groups of a Headscale policy written in HuJSON.
package policy

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/tailscale/hujson"
)

// validGroupName limits group names to characters that need no escaping anywhere.
var validGroupName = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func ValidGroupName(name string) bool {
	return validGroupName.MatchString(name)
}

// Change names the members of a group by their comments, or by the members themselves.
type Change struct {
	Group    string
	From, To []string
}

// SetGroups rewrites the groups section as a whole and formats the whole policy, keeping the comments
// outside the section. Groups already in the section but not in the groups argument are emptied rather
// than removed, so rules that use them stay valid and match nobody.
func SetGroups(policy string, groups map[string][]string, comments map[string]string) (string, []Change, error) {
	doc, err := hujson.Parse([]byte(policy))
	if err != nil {
		return "", nil, fmt.Errorf("parsing the policy (is one loaded?): %w", err)
	}
	root, ok := doc.Value.(*hujson.Object)
	if !ok {
		return "", nil, errors.New("the policy is not a JSON object")
	}
	i, err := groupsIndex(root)
	if err != nil {
		return "", nil, err
	}
	if i < 0 {
		root.Members = slices.Insert(root.Members, 0, hujson.ObjectMember{Name: hujson.Value{Value: hujson.String("groups")}})
		i = 0
	}
	section := &root.Members[i].Value
	current, oldComments := currentGroups(section.Value)

	wanted := map[string][]string{}
	for group := range current {
		wanted[group] = []string{}
	}
	for group, members := range groups {
		wanted[group] = normalized(members)
	}
	value, err := hujson.Parse([]byte(renderGroups(wanted, comments)))
	if err != nil {
		return "", nil, fmt.Errorf("writing the groups: %w", err)
	}
	section.Value = value.Value
	doc.Format()
	return doc.String(), diff(current, wanted, oldComments, comments), nil
}

// keyDelimiters are ignored, along with case, when Headscale matches a policy key, as in Headscale's go-json-experiment/json.
var keyDelimiters = strings.NewReplacer("-", "", "_", "")

func groupsIndex(root *hujson.Object) (int, error) {
	index := -1
	for i, field := range root.Members {
		switch k := key(field); {
		case k == "groups" && index >= 0:
			// Headscale might read the other one.
			return 0, errors.New(`the policy has more than one "groups" key`)
		case k == "groups":
			index = i
		case strings.EqualFold(keyDelimiters.Replace(k), "groups"):
			// Headscale would read it as "groups" too; one spelling keeps edits unambiguous.
			return 0, fmt.Errorf(`the policy has the key %q; rename it to "groups"`, k)
		}
	}
	return index, nil
}

// currentGroups reads the members of each group and the comments after them. Anything else in the
// section counts as nothing: the section is rewritten as a whole.
func currentGroups(section hujson.ValueTrimmed) (map[string][]string, map[string]string) {
	groups, comments := map[string][]string{}, map[string]string{}
	obj, _ := section.(*hujson.Object)
	if obj == nil {
		return groups, comments
	}
	for _, field := range obj.Members {
		group := key(field)
		if groups[group] == nil {
			groups[group] = []string{}
		}
		list, _ := field.Value.Value.(*hujson.Array)
		if list == nil {
			continue
		}
		for i, element := range list.Elements {
			member, ok := element.Value.(hujson.Literal)
			if !ok || member.Kind() != '"' {
				continue
			}
			groups[group] = append(groups[group], member.String())
			// hujson keeps a comment after the comma with the next element, or after the last one with the array.
			after := list.AfterExtra
			if i+1 < len(list.Elements) {
				after = list.Elements[i+1].BeforeExtra
			}
			if comment := lineComment(after); comment != "" {
				comments[member.String()] = comment
			}
		}
	}
	return groups, comments
}

func lineComment(extra []byte) string {
	line, _, _ := bytes.Cut(extra, []byte("\n"))
	text, ok := strings.CutPrefix(strings.TrimSpace(string(line)), "//")
	if !ok {
		return ""
	}
	text = strings.TrimSpace(text)
	if unquoted, err := strconv.Unquote(text); err == nil {
		return unquoted
	}
	return text
}

func diff(current, wanted map[string][]string, oldComments, comments map[string]string) []Change {
	var changes []Change
	for _, group := range slices.Sorted(maps.Keys(wanted)) {
		from := normalized(current[group])
		if !slices.Equal(from, wanted[group]) {
			changes = append(changes, Change{Group: group, From: label(from, oldComments), To: label(wanted[group], comments)})
		}
	}
	return changes
}

// normalized sorts and deduplicates members, so the order and repeats in either source make no change.
func normalized(members []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(members)))
}

func label(members []string, comments map[string]string) []string {
	labels := make([]string, len(members))
	for i, member := range members {
		labels[i] = cmp.Or(comments[member], member)
	}
	return labels
}

// renderGroups puts each member on its own line, because a line comment ends only at the end of
// the line. Format indents it.
func renderGroups(groups map[string][]string, comments map[string]string) string {
	var b strings.Builder
	b.WriteString("{\n")
	for _, group := range slices.Sorted(maps.Keys(groups)) {
		b.WriteString(string(hujson.String(group)) + ": [")
		for _, member := range groups[group] {
			b.WriteString("\n" + string(hujson.String(member)) + ",")
			if comment := comments[member]; comment != "" {
				b.WriteString(" // " + commentText(comment))
			}
		}
		if len(groups[group]) > 0 {
			b.WriteString("\n")
		}
		b.WriteString("],\n")
	}
	b.WriteString("}")
	return b.String()
}

var plainComment = regexp.MustCompile(`^[A-Za-z0-9@._+ -]+$`)

// commentText quotes a comment that isn't plain text, so that a line break can't end the comment
// and turn the rest of it into policy.
func commentText(comment string) string {
	if plainComment.MatchString(comment) {
		return comment
	}
	return strconv.QuoteToASCII(comment)
}

func key(field hujson.ObjectMember) string {
	return field.Name.Value.(hujson.Literal).String()
}
