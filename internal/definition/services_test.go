package definition

import (
	"reflect"
	"strings"
	"testing"
)

func TestServicesAreReadWithTheirCommandAndUser(t *testing.T) {
	definition := mustParse(t, minimal+`services:
  - name: postgresql
    command: [/usr/lib/postgresql/16/bin/postgres, -D, /var/lib/postgresql/data]
    user: postgres
  - name: web-dashboard
    command:
      - /usr/local/bin/token-tracker
      - --title
      - Token Tracker
    user: agent
`)

	want := []Service{
		{Name: "postgresql", Command: []string{"/usr/lib/postgresql/16/bin/postgres", "-D", "/var/lib/postgresql/data"}, User: "postgres"},
		{Name: "web-dashboard", Command: []string{"/usr/local/bin/token-tracker", "--title", "Token Tracker"}, User: "agent"},
	}
	if !reflect.DeepEqual(definition.Services, want) {
		t.Errorf("services = %+v, want %+v", definition.Services, want)
	}
}

func TestServiceNameLengthMatchesTheHelper(t *testing.T) {
	const entry = "services:\n  - name: "
	const rest = "\n    command: [/usr/bin/web]\n    user: agent\n"
	name := strings.Repeat("a", 64)
	definition := mustParse(t, minimal+entry+name+rest)
	if got := definition.Services[0].Name; got != name {
		t.Errorf("service name = %q, want %q", got, name)
	}

	name += "a"
	wantProblems(t, minimal+entry+name+rest,
		`line 7: field "name" must be a service name of 1 to 64 characters, using lower-case letters, digits and single hyphens between them, such as "web-ui"; it is "`+name+`"`)
}

func TestServiceThatBreaksTheRulesIsRejected(t *testing.T) {
	for name, tc := range map[string]struct{ service, want string }{
		"unknown field": {
			"  - name: web\n    command: [/usr/bin/web]\n    user: agent\n    restart: always\n",
			`line 10: unknown field "restart" in a service; its fields are name, command and user`,
		},
		"no space after the name colon": {
			"  - name:web\n",
			`line 7: YAML reads this as a single value. Put a space after "name:"`,
		},
		"no command": {
			"  - name: web\n    user: agent\n",
			`line 7: a service needs the field "command"`,
		},
		"no user": {
			"  - name: web\n    command: [/usr/bin/web]\n",
			`line 7: a service needs the field "user"`,
		},
		"command as one text": {
			"  - name: web\n    command: /usr/bin/web --port 8080\n    user: agent\n",
			`line 8: field "command" must be a list with the program's absolute path first and each argument in its own entry, such as [/usr/bin/web, --port, "8080"], not a single value`,
		},
		"program and arguments in one entry": {
			"  - name: web\n    command:\n      - /usr/bin/web --port 8080\n    user: agent\n",
			`line 9: the program and its arguments share one entry. Write the program's absolute path and each argument in separate entries, such as [/usr/bin/web, --port, "8080"]`,
		},
		"relative program and arguments in one entry": {
			"  - name: web\n    command: [web --port 8080]\n    user: agent\n",
			`line 8: the program and its arguments share one entry. Write the program's absolute path and each argument in separate entries, such as [/usr/bin/web, --port, "8080"]`,
		},
		"empty command": {
			"  - name: web\n    command: []\n    user: agent\n",
			`line 8: field "command" needs at least the program to run`,
		},
		"program looked up by name": {
			"  - name: web\n    command: [web, --port, \"8080\"]\n    user: agent\n",
			`line 8: the program of a service must be an absolute path such as /usr/local/bin/tool, made of parts between single "/" that hold letters, digits and the characters . _ + @ - and do not start with "-", without "." or ".." as a part; it is "web"`,
		},
		"number as argument": {
			"  - name: web\n    command: [/usr/bin/web, --port, 8080]\n    user: agent\n",
			`line 8: an argument of a service must be text. YAML interprets this unquoted value as a number. Write "8080" with the quotes`,
		},
		"empty argument": {
			"  - name: web\n    command: [/usr/bin/web, \"\"]\n    user: agent\n",
			`line 8: an argument of a service is empty. Give it a value`,
		},
		"argument that is too long": {
			"  - name: web\n    command: [/usr/bin/web, " + strings.Repeat("a", 201) + "]\n    user: agent\n",
			`line 8: an argument of a service is 201 characters long; the limit is 200`,
		},
		// A run of spaces could push the rest of an argument onto a row of
		// its own in a preview.
		"argument with a run of spaces": {
			"  - name: web\n    command: [/usr/bin/web, --label, \"a  b\", --debug]\n    user: agent\n",
			`line 8: an argument of a service must hold single spaces between its words and none at its start or end. Check "a  b"`,
		},
		"argument with a line break": {
			"  - name: web\n    command: [/usr/bin/web, \"a\\nb\"]\n    user: agent\n",
			`line 8: an argument of a service must be one line; write the value on one line, without ">" or "|" in front`,
		},
		"name": {
			"  - name: Web Server\n    command: [/usr/bin/web]\n    user: agent\n",
			`line 7: field "name" must be a service name of 1 to 64 characters, using lower-case letters, digits and single hyphens between them, such as "web-ui"; it is "Web Server"`,
		},
		"consecutive hyphens in name": {
			"  - name: web--ui\n    command: [/usr/bin/web]\n    user: agent\n",
			`line 7: field "name" must be a service name of 1 to 64 characters, using lower-case letters, digits and single hyphens between them, such as "web-ui"; it is "web--ui"`,
		},
		"user": {
			"  - name: web\n    command: [/usr/bin/web]\n    user: \"0:0\"\n",
			`line 9: field "user" must be the name of a user account: it starts with a lower-case letter or "_" and holds at most 32 lower-case letters, digits and the characters _ -; it is "0:0"`,
		},
		"same name twice": {
			"  - name: web\n    command: [/usr/bin/web]\n    user: agent\n  - name: web\n    command: [/usr/bin/other]\n    user: agent\n",
			`line 10: the service "web" is declared a second time; it is already declared on line 7`,
		},
		"not a list": {
			"  name: web\n",
			`line 7: field "services" must be a list, each entry on a line of its own that starts with "- ", not a set of fields`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			wantProblems(t, minimal+"services:\n"+tc.service, tc.want)
		})
	}
}
