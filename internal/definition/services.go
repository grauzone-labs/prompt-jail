package definition

import (
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Service is a program that the helper keeps running in the agent container
// for as long as the component is installed, such as a database server or
// the web interface of a tool.
type Service struct {
	// Name identifies the service among those of the definition.
	Name string
	// Command is the program to run, as an absolute path, and its
	// arguments. No shell reads it.
	Command []string
	// User is the name of the user account the service runs under.
	User string
}

// longestArgument is the largest number of characters of one argument of a
// service.
const longestArgument = 200

var serviceFields = []string{"name", "command", "user"}

// services reads the services of a definition.
func (r *reader) services(node *yaml.Node) []Service {
	entries, ok := r.list(node, field("services"))
	if !ok {
		return nil
	}
	var services []Service
	firstLine := map[string]int{}
	for _, entry := range entries {
		const what = "a service"
		fields, ok := r.listEntryFields(entry, what, serviceFields...)
		if !ok {
			continue
		}
		var service Service
		r.required(entry, entry, fields, what, "name", "command", "user")
		if value, set := fields["name"]; set {
			service.Name = r.matching(value, field("name"), wrongServiceName)
		}
		if value, set := fields["command"]; set {
			service.Command = r.command(value)
		}
		if value, set := fields["user"]; set {
			service.User = r.matching(value, field("user"), userName)
		}
		if line, seen := firstLine[service.Name]; seen {
			r.problem(entry, "the service %q is declared a second time; it is already declared on line %d", service.Name, line)
		} else if service.Name != "" {
			firstLine[service.Name] = entry.Line
		}
		services = append(services, service)
	}
	return services
}

// The helper's services file uses this spelling and length limit too.
var serviceName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func wrongServiceName(value string) string {
	if len(value) > 64 || !serviceName.MatchString(value) {
		return `be a service name of 1 to 64 characters, using lower-case letters, digits and single hyphens between them, such as "web-ui"`
	}
	return ""
}

// command reads the command of a service: the program, then its arguments.
func (r *reader) command(node *yaml.Node) []string {
	const example = `[/usr/bin/web, --port, "8080"]`
	const listForm = "a list with the program's absolute path first and each argument in its own entry, such as " + example
	if !r.kind(node, field("command"), yaml.SequenceNode, listForm) {
		return nil
	}
	entries := node.Content
	if len(entries) == 0 {
		r.problem(node, `field "command" needs at least the program to run`)
		return nil
	}
	first := entries[0]
	var program string
	if first.Kind == yaml.ScalarNode && strings.Contains(strings.Trim(first.Value, " "), " ") {
		r.problem(first, "the program and its arguments share one entry. Write the program's absolute path and each argument in separate entries, such as %s", example)
	} else {
		program = r.matching(first, "the program of a service", absolutePath)
	}
	command := []string{program}
	for _, entry := range entries[1:] {
		argument, _ := r.text(entry, "an argument of a service", textRule{limit: longestArgument, singleSpaces: true})
		command = append(command, argument)
	}
	return command
}

var userName = patternForm(
	`^[a-z_][a-z0-9_-]{0,31}$`,
	`be the name of a user account: it starts with a lower-case letter or "_" and holds at most 32 lower-case letters, digits and the characters _ -`,
)
