//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// These tests need no root. They check which user and groups a root helper
// selects for a service and how it passes those credentials
// to the launcher. main_test.go describes the tests that run the helper as
// a separate process.

func TestHelperThatRunsAsRootGivesAServiceTheUserAndGroupsOfItsAccount(t *testing.T) {
	account, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	const root = 0

	got, err := credentialOf(account, root)

	if err != nil {
		t.Fatal(err)
	}
	if got == nil || int(got.Uid) != os.Getuid() || int(got.Gid) != os.Getgid() {
		t.Fatalf("credential = %+v, want user %d and group %d", got, os.Getuid(), os.Getgid())
	}
	if got.NoSetGroups {
		t.Error("the service would keep the groups of root, want them replaced by those of the account")
	}
	groups := []int{}
	for _, group := range got.Groups {
		groups = append(groups, int(group))
	}
	slices.Sort(groups)
	if want := groupsOf(t, account.Username); !slices.Equal(groups, want) {
		t.Errorf("credential has the groups %v, want those of the account: %v", groups, want)
	}
}

// groupsOf returns the IDs of the groups of a user, sorted, as the program
// "id" reports them.
func groupsOf(t *testing.T, username string) []int {
	t.Helper()
	out, err := exec.Command("id", "-G", username).Output()
	if err != nil {
		t.Skipf("cannot ask the program id for the groups of %s: %v", username, err)
	}
	var groups []int
	for _, field := range strings.Fields(string(out)) {
		group, err := strconv.Atoi(field)
		if err != nil {
			t.Fatalf("id -G %s printed %q", username, out)
		}
		groups = append(groups, group)
	}
	slices.Sort(groups)
	return groups
}

func TestLauncherIsToldTheUserAndGroupsOfTheService(t *testing.T) {
	for _, credential := range []*syscall.Credential{
		nil,
		{Uid: 1000, Gid: 1000},
		{Uid: 999, Gid: 998, Groups: []uint32{998, 27, 4294967294}},
		{Uid: 0, Gid: 0, Groups: []uint32{0}},
	} {
		told := launcherArguments(declaration{Name: "database", Command: []string{"/usr/bin/postgres", "-D", "/data"}}, credential)

		if len(told) != 5 || told[0] != launcherName || !slices.Equal(told[2:], []string{"/usr/bin/postgres", "-D", "/data"}) {
			t.Fatalf("the launcher is started with %q, want its name, the user and the command", told)
		}
		understood, err := decodeCredential(told[1])
		if err != nil {
			t.Fatalf("the launcher does not understand %q: %v", told[1], err)
		}
		same := (understood == nil) == (credential == nil)
		if same && credential != nil {
			same = understood.Uid == credential.Uid && understood.Gid == credential.Gid && slices.Equal(understood.Groups, credential.Groups)
		}
		if !same {
			t.Errorf("the launcher understands %q as %+v, want %+v", told[1], understood, credential)
		}
	}
}

func TestLauncherRefusesAUserItDoesNotUnderstand(t *testing.T) {
	for _, word := range []string{"1000", "1000:1000", "1000:1000:27:4", "agent:1000:", "1000:-1:", "1000:1000:27,", "4294967296:1000:"} {
		if credential, err := decodeCredential(word); err == nil {
			t.Errorf("the launcher understands %q as %+v, want it refused", word, credential)
		}
	}
}
