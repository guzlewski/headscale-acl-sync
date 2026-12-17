package policy

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestSetGroupsOnlyRewritesChangedGroups(t *testing.T) {
	acl, err := os.ReadFile("testdata/acl.hujson")
	if err != nil {
		t.Fatal(err)
	}
	groups := map[string][]string{ // group:server is missing, so it is emptied
		"group:admin":       {"bob@example.com", "alice@example.com"},
		"group:kvm":         {},
		"group:iot-online":  nil,
		"group:iot-offline": {},
		"group:nas-web":     {"alice@example.com"},
		"group:nas-smb":     {},
		"group:new":         {"carol@example.com"},
	}

	got, changes, err := SetGroups(string(acl), groups)

	if err != nil {
		t.Fatal(err)
	}
	want := strings.NewReplacer(
		`"group:admin": [],`, `"group:admin": ["alice@example.com", "bob@example.com"],`,
		`"group:server": ["alice@example.com"],`, `"group:server": [],`,
		`"group:nas-smb": []`, `"group:nas-smb": [],`+"\n    "+`"group:new": ["carol@example.com"]`,
	).Replace(string(acl))
	if got != want {
		t.Errorf("policy:\n%s\nwant:\n%s", got, want)
	}
	wantChanges := []Change{
		{"group:admin", []string{}, []string{"alice@example.com", "bob@example.com"}},
		{"group:new", nil, []string{"carol@example.com"}},
		{"group:server", []string{"alice@example.com"}, []string{}},
	}
	if !reflect.DeepEqual(changes, wantChanges) {
		t.Errorf("changes %v, want %v", changes, wantChanges)
	}
}

func TestSetGroupsKeepsTheLayout(t *testing.T) {
	groups := map[string][]string{"group:a": {"x@example.com"}, "group:b": {"y@example.com", "z@example.com"}}
	tests := []struct{ name, policy, want string }{
		{
			"trailing commas and comments",
			`// Policy
{
	// Synced from Authentik
	"groups": {
		"group:a": /* before */ ["old@example.com"] /* after */, // a
	},
}
`,
			`// Policy
{
	// Synced from Authentik
	"groups": {
		"group:a": /* before */ ["x@example.com"] /* after */, // a
		"group:b": ["y@example.com", "z@example.com"],
	},
}
`,
		},
		{
			"comment on the last line without a trailing comma",
			"{\n  \"groups\": {\n    \"group:a\": [] // a\n  }\n}",
			"{\n  \"groups\": {\n    \"group:a\": [\"x@example.com\"], // a\n    \"group:b\": [\"y@example.com\", \"z@example.com\"]\n  }\n}",
		},
		{
			"comment before the last group",
			"{\n  \"groups\": {\n    /* synced */ \"group:a\": [],\n  },\n}",
			"{\n  \"groups\": {\n    /* synced */ \"group:a\": [\"x@example.com\"],\n    \"group:b\": [\"y@example.com\", \"z@example.com\"],\n  },\n}",
		},
		{
			"CRLF line endings",
			"{\r\n  \"groups\": {\r\n    \"group:a\": [] // a\r\n  }\r\n}\r\n",
			"{\r\n  \"groups\": {\r\n    \"group:a\": [\"x@example.com\"], // a\r\n    \"group:b\": [\"y@example.com\", \"z@example.com\"]\r\n  }\r\n}\r\n",
		},
		{
			"one line",
			`{"groups": {"group:a": []}, "acls": []}`,
			`{"groups": {"group:a": ["x@example.com"], "group:b": ["y@example.com", "z@example.com"]}, "acls": []}`,
		},
		{
			"empty groups: formatted as a whole",
			`{"groups": {}, "acls": []}`,
			"{\"groups\": {\n\t\"group:a\": [\"x@example.com\"],\n\t\"group:b\": [\"y@example.com\", \"z@example.com\"]\n}, \"acls\": []}\n",
		},
		{
			"no groups: formatted as a whole",
			`{"acls": []}`,
			"{\"acls\": [], \"groups\": {\n\t\"group:a\": [\"x@example.com\"],\n\t\"group:b\": [\"y@example.com\", \"z@example.com\"]\n}}\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := SetGroups(tt.policy, groups)

			if err != nil || got != tt.want {
				t.Errorf("error %v, policy:\n%s\nwant:\n%s", err, got, tt.want)
			}
		})
	}
}

func TestSetGroupsLeavesAPolicyInSyncAlone(t *testing.T) {
	policy := `{"groups": {"group:a": ["y@example.com", "x@example.com"], "group:empty": []}} // any order`
	groups := map[string][]string{"group:a": {"x@example.com", "y@example.com"}, "group:empty": nil}

	got, changes, err := SetGroups(policy, groups)

	if err != nil || got != policy || changes != nil {
		t.Errorf("SetGroups() = %q, %v, %v; want the policy unchanged", got, changes, err)
	}
}

func TestSetGroupsRejectsPoliciesItCannotEdit(t *testing.T) {
	tests := []struct{ name, policy, wantErr string }{
		{"no policy", "", "is one loaded?"},
		{"invalid", `{"groups": }`, "parsing the policy"},
		{"not an object", `[]`, "not a JSON object"},
		{"groups in another case", `{"Groups": {}}`, `rename it to "groups"`},
		{"groups twice", `{"groups": {}, "groups": {}}`, `more than one "groups" key`},
		{"groups not an object", `{"groups": null}`, `"groups" in the policy is not an object`},
		{"group not a list", `{"groups": {"group:a": "x"}}`, `group "group:a" is not a list`},
		{"member not a string", `{"groups": {"group:a": [1]}}`, `group "group:a" has a member that is not a string`},
		{"group twice", `{"groups": {"group:a": [], "group:a": []}}`, `group "group:a" more than once`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := SetGroups(tt.policy, map[string][]string{"group:a": {"x@example.com"}})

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
