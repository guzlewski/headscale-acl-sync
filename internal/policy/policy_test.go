package policy

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tailscale/hujson"
)

var (
	testGroups   = map[string][]string{"group:b": {"https://sso.test/2@"}, "group:a": {"x@example.com", "https://sso.test/1@", "x@example.com"}}
	testComments = map[string]string{"https://sso.test/1@": "alice@example.com", "https://sso.test/2@": "bob"}
	testSection  = `{
		"group:a": [
			"https://sso.test/1@", // alice@example.com
			"x@example.com",
		],
		"group:b": [
			"https://sso.test/2@", // bob
		],
	}`
)

// mustSetGroups also checks that setting the same groups again leaves the result alone.
func mustSetGroups(t *testing.T, policy string, groups map[string][]string, comments map[string]string) (string, []Change) {
	t.Helper()
	got, changes, err := SetGroups(policy, groups, comments)
	if err != nil {
		t.Fatal(err)
	}
	if again, changesAgain, err := SetGroups(got, groups, comments); err != nil || again != got || changesAgain != nil {
		t.Errorf("setting the groups again = %q, %v, %v; want no change", again, changesAgain, err)
	}
	return got, changes
}

func TestSetGroupsRewritesTheGroupsSectionAndFormatsThePolicy(t *testing.T) {
	policy := "// Policy\r\n{\r\n  // Synced from Authentik\r\n  \"groups\": /* kept */ {\r\n" +
		"    // replaced\r\n    \"group:old\": [\"y@example.com\", /* note */ 1], // replaced\r\n" +
		"    \"group:a\": [\"https://sso.test/1@\", // alice@old.example.com\r\n    // retired\r\n    \"z@example.com\",\r\n    ],\r\n  }, // kept\r\n" +
		"  \"acls\": [\r\n    { \"action\": \"accept\", \"src\": [\"group:old\"], \"dst\": [\"*:*\"] } // kept\r\n  ]\r\n}\r\n"

	got, changes := mustSetGroups(t, policy, testGroups, testComments)

	want := `// Policy
{
	// Synced from Authentik
	"groups": /* kept */ {
		"group:a": [
			"https://sso.test/1@", // alice@example.com
			"x@example.com",
		],
		"group:b": [
			"https://sso.test/2@", // bob
		],
		"group:old": [],
	}, // kept
	"acls": [
		{"action": "accept", "src": ["group:old"], "dst": ["*:*"]}, // kept
	],
}
`
	if got != want {
		t.Errorf("policy:\n%s\nwant:\n%s", got, want)
	}
	wantChanges := []Change{
		{"group:a", []string{"alice@old.example.com", "z@example.com"}, []string{"alice@example.com", "x@example.com"}},
		{"group:b", []string{}, []string{"bob"}},
		{"group:old", []string{"y@example.com"}, []string{}},
	}
	if !reflect.DeepEqual(changes, wantChanges) {
		t.Errorf("changes %q, want %q", changes, wantChanges)
	}
}

func TestSetGroupsReplacesAMissingOrMalformedSection(t *testing.T) {
	const onlyGroups = `{"groups": {
	"group:a": [
		"https://sso.test/1@", // alice@example.com
		"x@example.com",
	],
	"group:b": [
		"https://sso.test/2@", // bob
	],
}}
`
	tests := []struct{ name, policy, want string }{
		{"no groups", "{\n  // Rules\n  \"acls\": [],\n}", "{\n\t\"groups\": " + testSection + ",\n\t// Rules\n\t\"acls\": [],\n}\n"},
		{"empty policy", `{}`, onlyGroups},
		{"groups not an object", `{"groups": null}`, onlyGroups},
		{"group not a list", "{\n\"groups\": {\"group:a\": \"x\", \"group:b\": [1]},\n}", "{\n\t\"groups\": " + testSection + ",\n}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got, _ := mustSetGroups(t, tt.policy, testGroups, testComments); got != tt.want {
				t.Errorf("policy:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

func TestSetGroupsUpdatesCommentsWithoutReportingAChange(t *testing.T) {
	policy := "{\n\t\"groups\": " + strings.Replace(testSection, "// bob", "// bob@old.example.com", 1) + ",\n}\n"

	got, changes := mustSetGroups(t, policy, testGroups, testComments)

	if want := "{\n\t\"groups\": " + testSection + ",\n}\n"; got != want || changes != nil {
		t.Errorf("policy %q, changes %v; want %q and no change", got, changes, want)
	}
}

func TestSetGroupsQuotesCommentsThatArentPlainText(t *testing.T) {
	tests := map[string]string{
		"x\n\"group:evil\": [\"*\"],": `"x\n\"group:evil\": [\"*\"],"`,
		"alice\nbob":                  `"alice\nbob"`,
		"a/b":                         `"a/b"`,
		"\u202eevil":                  `"\u202eevil"`,
	}
	groups := map[string][]string{"group:a": {"https://sso.test/1@"}}
	for comment, quoted := range tests {
		t.Run(quoted, func(t *testing.T) {
			got, _ := mustSetGroups(t, `{}`, groups, map[string]string{"https://sso.test/1@": comment})

			if want := "{\"groups\": {\n\t\"group:a\": [\n\t\t\"https://sso.test/1@\", // " + quoted + "\n\t],\n}}\n"; got != want {
				t.Errorf("policy:\n%s\nwant:\n%s", got, want)
			}
			_, changes, err := SetGroups(got, map[string][]string{}, nil)
			if err != nil || len(changes) != 1 || !slices.Equal(changes[0].From, []string{comment}) {
				t.Errorf("changes %q, %v; want the comment unquoted", changes, err)
			}
		})
	}
}

func TestSetGroupsEscapesGroupNamesAndMembers(t *testing.T) {
	groups := map[string][]string{"group:a": {`x", "evil@`}}

	got, _ := mustSetGroups(t, `{"groups": {"group:q\"x": []}}`, groups, nil)

	standard, err := hujson.Standardize([]byte(got))
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct{ Groups map[string][]string }
	if err := json.Unmarshal(standard, &parsed); err != nil {
		t.Fatal(err)
	}
	if want := map[string][]string{"group:a": {`x", "evil@`}, `group:q"x`: {}}; !reflect.DeepEqual(parsed.Groups, want) {
		t.Errorf("groups read back %q, want %q", parsed.Groups, want)
	}
}

func TestSetGroupsLeavesAPolicyInSyncAlone(t *testing.T) {
	policy := "{\"groups\": {\n\t\"group:a\": [\n\t\t\"x@example.com\",\n\t\t\"y@example.com\",\n\t],\n\t\"group:empty\": [],\n}} // kept\n"
	groups := map[string][]string{"group:a": {"y@example.com", "x@example.com"}, "group:empty": nil}

	got, changes, err := SetGroups(policy, groups, nil)

	if err != nil || got != policy || changes != nil {
		t.Errorf("SetGroups() = %q, %v, %v; want the policy unchanged", got, changes, err)
	}
}

func TestSetGroupsReportsOnlyChangedMembers(t *testing.T) {
	policy := `{"groups": {"group:a": ["y@example.com", "x@example.com", "x@example.com"]}}`
	groups := map[string][]string{"group:a": {"x@example.com", "y@example.com"}, "group:new": nil}

	got, changes := mustSetGroups(t, policy, groups, nil)

	if want := "{\"groups\": {\n\t\"group:a\": [\n\t\t\"x@example.com\",\n\t\t\"y@example.com\",\n\t],\n\t\"group:new\": [],\n}}\n"; got != want || changes != nil {
		t.Errorf("policy %q, changes %v; want %q and no change", got, changes, want)
	}
}

func TestSetGroupsRejectsPoliciesItCannotEdit(t *testing.T) {
	tests := []struct{ name, policy, wantErr string }{
		{"no policy", "", "is one loaded?"},
		{"invalid", `{"groups": }`, "parsing the policy"},
		{"not an object", `[]`, "not a JSON object"},
		{"groups in another case", `{"Groups": {}}`, `rename it to "groups"`},
		{"groups with an underscore", `{"group_s": {}}`, `the key "group_s"; rename it to "groups"`},
		{"groups with a dash and another case", `{"Gro-ups": {}}`, `the key "Gro-ups"; rename it to "groups"`},
		{"groups and a variant", `{"groups": {}, "_groups": {}}`, `the key "_groups"; rename it to "groups"`},
		{"groups twice", `{"groups": {}, "groups": {}}`, `more than one "groups" key`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := SetGroups(tt.policy, map[string][]string{"group:a": {"x@example.com"}}, nil)

			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidGroupName(t *testing.T) {
	for name, want := range map[string]bool{
		"admin": true, "nas-web": true, "Ops_1.eu": true,
		"": false, "a/b": false, "a~b": false, "a b": false, `a"b`: false, "a:b": false, "żółw": false,
	} {
		if got := ValidGroupName(name); got != want {
			t.Errorf("ValidGroupName(%q) = %v, want %v", name, got, want)
		}
	}
}
