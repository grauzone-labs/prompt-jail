//go:build linux && !android && (amd64 || arm64)

package helper_test

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// invocation is what one run of the helper produced that ended by itself.
type invocation struct {
	stdout   string
	stderr   string
	exitCode int
}

// runHelper runs the helper with args and waits for its end. It is for
// command lines with which the helper does not start its work.
func runHelper(t *testing.T, args ...string) invocation {
	t.Helper()
	return runHelperIn(t, besideOtherProcesses, args...)
}

// runHelperIn is runHelper for a helper in the given place.
func runHelperIn(t *testing.T, where place, args ...string) invocation {
	t.Helper()
	cmd := exec.Command(testProgram(), append([]string{runAsHelper}, args...)...)
	// See endWithTheTests.
	stdin, held, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	defer held.Close()
	cmd.Stdin = stdin
	return runToExit(t, where, cmd, patience)
}

func TestHelpNamesEveryOptionAndShowsExamples(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"--help", "--services", "/nowhere"}} {
		got := runHelper(t, args...)

		if got.exitCode != 0 || got.stderr != "" {
			t.Fatalf("%q = exit code %d, stderr %q, want the help on stdout", args, got.exitCode, got.stderr)
		}
		for _, want := range []string{
			"Usage:\n  prompt-jail-helper [options]\n",
			"Examples:\n",
			"\n  prompt-jail-helper --services /etc/prompt-jail/services.json\n",
			"      --management-listen 10.89.0.2:2222 \\\n",
			"  # Allow 8 seconds before SIGKILL and up to 8 seconds for the restart wait",
			"      --stop-timeout 8s\n",
			"      --services file ",
			"      --management-listen address ",
			"      --management-key file ",
			"Read the public half of the management key from file",
			"      --stop-timeout time ",
			"Set the time before SIGKILL and the maximum restart wait",
			"If a service is stopping, a start request waits for its process to end.",
			"This wait has no fixed deadline.",
			"After a stop or exit, the restart wait gives the previous process group",
			"up to the same --stop-timeout to empty.",
			"fails. You can try again later.",
			"A stop during the restart wait cancels the pending start.",
			"(default 5s)",
			"  -h, --help ",
			"      --version ",
			"Signals:\n",
			"Exit codes:\n",
			"  1  the helper failed to start or ended because of an internal error",
		} {
			if !strings.Contains(got.stdout, want) {
				t.Errorf("%q: the help lacks %q:\n%s", args, want, got.stdout)
			}
		}
	}
}

func TestCommandLineThatIsNotUnderstoodIsRefusedBeforeAnythingRuns(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown option", []string{"--colour"}, `unknown option "--colour"`},
		{"unknown letter", []string{"-x"}, `unknown option "-x"`},
		{"missing value", []string{"--services"}, "option --services needs a value"},
		{"argument", []string{"start"}, `unexpected argument "start"`},
		{"stop timeout without unit", []string{"--stop-timeout", "5"},
			`invalid value "5" for option --stop-timeout: use a time greater than zero with a unit, such as "500ms", "5s" or "1m30s"`},
		{"stop timeout of zero", []string{"--stop-timeout", "0s"},
			`invalid value "0s" for option --stop-timeout: use a time greater than zero with a unit, such as "500ms", "5s" or "1m30s"`},
		{"address without an IP address", []string{"--management-listen", ":2222", "--management-key", "/nowhere"},
			`invalid value ":2222" for option --management-listen: use an IP address and a port up to 65535, such as "10.89.0.2:2222"`},
		{"address with a name", []string{"--management-listen", "localhost:2222", "--management-key", "/nowhere"},
			`invalid value "localhost:2222" for option --management-listen: use an IP address and a port up to 65535, such as "10.89.0.2:2222"`},
		{"address with a port that is too large", []string{"--management-listen", "127.0.0.1:99999", "--management-key", "/nowhere"},
			`invalid value "127.0.0.1:99999" for option --management-listen: use an IP address and a port up to 65535, such as "10.89.0.2:2222"`},
		{"address without a port", []string{"--management-listen", "127.0.0.1", "--management-key", "/nowhere"},
			`invalid value "127.0.0.1" for option --management-listen: use an IP address and a port up to 65535, such as "10.89.0.2:2222"`},
		{"endpoint without a key", []string{"--management-listen", "127.0.0.1:0"},
			"option --management-listen needs --management-key: the endpoint accepts that key only"},
		{"key without an endpoint", []string{"--management-key", "/nowhere"},
			"option --management-key needs --management-listen: without an address there is no management endpoint"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A service that would leave a trace if the helper started it.
			dir := t.TempDir()
			args := append([]string{"--services", servicesFile(t, dir, service(t, "database", "serve", dir))}, tc.args...)

			got := runHelper(t, args...)

			want := invocation{
				stderr:   "prompt-jail-helper: " + tc.want + "\n" + `Run "prompt-jail-helper --help" for usage.` + "\n",
				exitCode: 2,
			}
			if got != want {
				t.Errorf("%q = %+v, want %+v", tc.args, got, want)
			}
			if exists(filepath.Join(dir, "ready")) {
				t.Error("the helper started a service")
			}
		})
	}
}

// The services file decides which programs run as which user. The helper
// refuses a file it does not fully understand.
func TestServicesFileThatIsNotUnderstoodIsRefused(t *testing.T) {
	account := currentUser(t)
	program := testProgram()
	declared := func(fields string) string { return `{"services":[` + fields + `]}` }
	entry := func(name string) string {
		return `{"name":` + jsonString(name) + `,"command":[` + jsonString(program) + `],"user":` + jsonString(account) + `}`
	}
	const badName = ` is not allowed: use at most 64 lower-case letters, digits and single hyphens between them, such as "web-interface"`
	check := func(name, content, message string) {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			file := writeFile(t, dir, "services.json", []byte(content), 0o644)

			got := runHelper(t, "--services", file)

			prefix := "prompt-jail-helper: services file " + file + ": "
			want := invocation{stderr: prefix + message + "\n", exitCode: 1}
			if got != want {
				t.Errorf("helper = %+v, want %+v", got, want)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		content string
		want    string
	}{
		{"empty", "", "the file is empty"},
		{"not JSON", "services: []",
			"not valid JSON in line 1: invalid character 's' looking for beginning of value"},
		{"a comma too many, on the third line", "{\n\"services\": [\n{\"name\": \"database\",}\n]}",
			"not valid JSON in line 3: invalid character '}' looking for beginning of object key string"},
		{"cut off", `{"services":[`, "not valid JSON: the file ends in the middle"},
		{"a list in place of the object", "[]", "line 1: the file must hold one object, in { and }"},
		{"something after the object", declared("") + "{}",
			"not understood: something follows the JSON object; the file holds one object and nothing else"},
		{"no services field", "{}",
			`the field "services" is missing: the file is an object with that one field, a list`},
		{"services that are no list", `{"services":"database"}`,
			`line 1: the field "services" must be a list, in [ and ]`},
		{"unknown field in the file", `{"services":[],"restart":"always"}`,
			`unknown field "restart": the file has the field "services", and a service has the fields "name", "command" and "user"`},
		{"unknown field in a service", declared(`{"name":"database","command":[` + jsonString(program) + `],"user":` + jsonString(account) + `,"environment":{}}`),
			`unknown field "environment": the file has the field "services", and a service has the fields "name", "command" and "user"`},
		{"service without a name", declared(`{"command":[` + jsonString(program) + `],"user":` + jsonString(account) + `}`),
			`service 1: the field "name" is missing`},
		{"name with a space", declared(entry("data base")), `service 1: the name "data base"` + badName},
		{"name with a capital letter", declared(entry("Database")), `service 1: the name "Database"` + badName},
		{"name that is too long", declared(entry(strings.Repeat("a", 65))),
			`service 1: the name "` + strings.Repeat("a", 65) + `"` + badName},
		{"name used twice", declared(entry("database") + "," + entry("database")),
			`service 2: the name "database" is used twice`},
		{"service without a command", declared(`{"name":"database","command":[],"user":` + jsonString(account) + `}`),
			`service 1 ("database"): the field "command" is missing or empty: give the program and its arguments as a list`},
		{"program that is an empty text", declared(`{"name":"database","command":["","-D"],"user":` + jsonString(account) + `}`),
			`service 1 ("database"): the field "command" begins with an empty text: its first entry is the program`},
		{"program without its folder", declared(`{"name":"database","command":["postgres","-D","/data"],"user":` + jsonString(account) + `}`),
			`service 1 ("database"): the program "postgres" is not an absolute path, such as "/usr/bin/postgres"`},
		{"service without a user", declared(entry("web-interface") + `,{"name":"database","command":[` + jsonString(program) + `]}`),
			`service 2 ("database"): the field "user" is missing: name the user the service runs as`},
	} {
		check(tc.name, tc.content, tc.want)
	}

	// The legacy JSON decoder (GOEXPERIMENT=nojsonv2) omits list indices
	// from field paths and words some syntax errors differently. Use the
	// field path to choose the exact message for the active decoder.
	numericCommand := declared(`{"name":"web","command":42,"user":"root"}`)
	var probe struct {
		Services []declaredService `json:"services"`
	}
	var typeError *json.UnmarshalTypeError
	if err := json.Unmarshal([]byte(numericCommand), &probe); !errors.As(err, &typeError) {
		t.Fatalf("decoding a numeric command: got %v, want a type error", err)
	}
	const nameType = `the field "name" must be a text in quotes`
	const commandType = `the field "command" must be a list of texts in quotes: the program and its arguments`
	for _, tc := range []struct {
		name    string
		content string
		current string
		legacy  string
	}{
		{"a literal newline inside a string", "{\"serv\nices\":[]}",
			"not valid JSON in line 1: invalid character '\\n' in string",
			"not valid JSON in line 1: invalid character '\\n' in string literal"},
		{"a service that is no object", declared(entry("database") + `,"web-interface"`),
			"line 1: service 2 must be an object, in { and }", "line 1: each service must be an object, in { and }"},
		{"a number starting the next line", declared("{\"name\":\n5}"),
			"line 2: service 1: " + nameType, "line 2: " + nameType},
		{"a name that is a number", declared(`{"name":5}`),
			"line 1: service 1: " + nameType, "line 1: " + nameType},
		{"a command that is one text", "{\"services\":[{\"name\":\"database\",\n\"command\":\"postgres -D /data\"}]}",
			"line 2: service 1: " + commandType, "line 2: " + commandType},
		{"a command that is a number", numericCommand,
			"line 1: service 1: " + commandType, "line 1: " + commandType},
	} {
		want := tc.current
		if typeError.Field == "services.command" {
			want = tc.legacy
		}
		check(tc.name, tc.content, want)
	}
}

// jsonString returns text as a JSON string.
func jsonString(text string) string {
	encoded, err := json.Marshal(text)
	if err != nil {
		panic(err)
	}
	return string(encoded)
}

// protectedFile is a file that tells the helper what to do, and how to
// make the helper read a file as that one.
type protectedFile struct {
	name string
	// valid is a content the helper accepts.
	valid func(t *testing.T) []byte
	// args returns the command line that makes the helper read the file.
	args func(t *testing.T, file string) []string
}

var protectedFiles = []protectedFile{
	{
		name:  "services file",
		valid: func(*testing.T) []byte { return []byte(`{"services":[]}`) },
		args:  func(_ *testing.T, file string) []string { return []string{"--services", file} },
	},
	{
		name:  "management key",
		valid: func(t *testing.T) []byte { return newKeyPair(t).public },
		args: func(_ *testing.T, file string) []string {
			return []string{"--management-listen", "127.0.0.1:0", "--management-key", file}
		},
	},
}

func TestFileThatCannotBeReadSafelyIsRefused(t *testing.T) {
	for _, protected := range protectedFiles {
		for _, tc := range []struct {
			name string
			mode os.FileMode
		}{
			{"writable by the group", 0o664},
			{"writable by everyone", 0o646},
		} {
			t.Run(protected.name+" "+tc.name, func(t *testing.T) {
				file := writeFile(t, t.TempDir(), "file", protected.valid(t), tc.mode)

				got := runHelper(t, protected.args(t, file)...)

				want := invocation{
					stderr: fmt.Sprintf("prompt-jail-helper: %s: %s can be changed by other users (mode %04o): take write access from group and others with \"chmod go-w %s\"\n",
						protected.name, file, tc.mode, file),
					exitCode: 1,
				}
				if got != want {
					t.Errorf("helper = %+v, want %+v", got, want)
				}
			})
		}
		// A file of another user. Without root, the tests cannot make one,
		// but in a user namespace every file of the system's root belongs
		// to a user that is neither root there nor the user of the tests.
		t.Run(protected.name+" that belongs to another user", func(t *testing.T) {
			const file = "/etc/passwd"
			if os.Getuid() == 0 {
				t.Skip("the tests run as root, to whom " + file + " belongs")
			}

			got := runHelperIn(t, asProcess1, protected.args(t, file)...)

			want := invocation{
				stderr: fmt.Sprintf("prompt-jail-helper: %s: %s belongs to the user with ID %s: it must belong to root or to the user the helper runs as; as root, \"chown root %s\" gives it to root\n",
					protected.name, file, unmappedUser(t), file),
				exitCode: 1,
			}
			if got != want {
				t.Errorf("helper = %+v, want %+v", got, want)
			}
		})
		t.Run(protected.name+" that is missing", func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "missing")

			got := runHelper(t, protected.args(t, file)...)

			want := invocation{stderr: "prompt-jail-helper: " + protected.name + ": open " + file + ": no such file or directory\n", exitCode: 1}
			if got != want {
				t.Errorf("helper = %+v, want %+v", got, want)
			}
		})
		t.Run(protected.name+" that is a folder", func(t *testing.T) {
			dir := t.TempDir()

			got := runHelper(t, protected.args(t, dir)...)

			want := invocation{stderr: "prompt-jail-helper: " + protected.name + ": " + dir + " is not a regular file\n", exitCode: 1}
			if got != want {
				t.Errorf("helper = %+v, want %+v", got, want)
			}
		})
	}
}

// unmappedUser returns the ID under which Linux shows, inside a user
// namespace, a user that has no ID there.
func unmappedUser(t *testing.T) string {
	t.Helper()
	id, err := os.ReadFile("/proc/sys/kernel/overflowuid")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(id))
}

func TestManagementKeyFileMustHoldOneKeyAndNothingElse(t *testing.T) {
	first, second := newKeyPair(t), newKeyPair(t)
	for _, tc := range []struct {
		name    string
		content []byte
		want    string
	}{
		{"empty", nil, `no public key in OpenSSH format found, such as "ssh-ed25519 AAAA..."`},
		{"not a key", []byte("management key\n"), "line 1 is not an OpenSSH public key"},
		{"two keys", append(append([]byte{}, first.public...), second.public...),
			"more than one key; a sandbox has one management key"},
		{"junk before the key", append([]byte("not a key\n"), first.public...),
			"line 1 is not an OpenSSH public key"},
		{"junk after the key", append(append([]byte{}, first.public...), []byte("not a key\n")...),
			"line 2 is not an OpenSSH public key"},
		{"carriage return within the key comment", []byte(strings.TrimSpace(string(first.public)) + " comment\rnot a key\n"),
			"line 1 is not an OpenSSH public key"},
		{"key with options", append([]byte(`command="service list" `), first.public...),
			"the key has options in front of it; give the key alone"},
		{"the private half of a key", privateHalf(t),
			`this is the private half of a key; give the public half, which ssh-keygen writes to the file that ends in ".pub"`},
		{"key of another kind", otherKindOfKey(t),
			`the key is of the kind "ecdsa-sha2-nistp256"; a management key is an Ed25519 key, whose line starts with "ssh-ed25519"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := writeFile(t, t.TempDir(), "management-key.pub", tc.content, 0o644)

			got := runHelper(t, "--management-listen", "127.0.0.1:0", "--management-key", file)

			want := invocation{stderr: "prompt-jail-helper: management key " + file + ": " + tc.want + "\n", exitCode: 1}
			if got != want {
				t.Errorf("helper = %+v, want %+v", got, want)
			}
		})
	}
}

func TestManagementKeyFileMayCarryACommentAndBlankLines(t *testing.T) {
	key := newKeyPair(t)
	line := strings.TrimSpace(string(key.public)) + " management key of sandbox demo\r\n"
	dir := t.TempDir()
	h := &managedHelper{managementKey: key}
	h.helperProcess = startHelperProcess(t, besideOtherProcesses,
		"--management-listen", "127.0.0.1:0",
		"--management-key", writeFile(t, dir, "management-key.pub", []byte("# the management key\r\n\r\n"+line+"\r\n"), 0o644))
	h.address, h.hostKey, _ = strings.Cut(h.waitForLine(t, "prompt-jail-helper: management endpoint listens on "), " with host key ")

	got := h.request(t, "service list")

	want := answer{stdout: `{"services":[]}` + "\n"}
	if got != want {
		t.Errorf("service list = %v, want %v", got, want)
	}
}

func TestAddressThatIsInUseEndsTheHelperBeforeAnyServiceStarts(t *testing.T) {
	first := startHelper(t, nil)
	dir := t.TempDir()

	got := runHelper(t,
		"--services", servicesFile(t, dir, service(t, "database", "serve", dir)),
		"--management-listen", first.address,
		"--management-key", writeFile(t, dir, "management-key.pub", newKeyPair(t).public, 0o644))

	want := invocation{
		stderr:   "prompt-jail-helper: management endpoint: listen tcp " + first.address + ": bind: address already in use\n",
		exitCode: 1,
	}
	if got != want {
		t.Errorf("helper = %+v, want %+v", got, want)
	}
	if exists(filepath.Join(dir, "ready")) {
		t.Error("the helper started a service")
	}
}

// otherKindOfKey returns a made-up public key that is not an Ed25519 key,
// as one line of an authorized_keys file.
func otherKindOfKey(t *testing.T) []byte {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	public, err := ssh.NewPublicKey(&private.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return ssh.MarshalAuthorizedKey(public)
}

// privateHalf returns the private half of a made-up key, as ssh-keygen
// writes it to a file.
func privateHalf(t *testing.T) []byte {
	t.Helper()
	_, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	block, err := ssh.MarshalPrivateKey(private, "")
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(block)
}
