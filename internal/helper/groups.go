//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"errors"
	"fmt"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// processGroups tracks groups that outlive their leaders. All methods run
// under services.mu. When the helper collects a leader and its group may
// still have members, leaderCollected records the group in two places.
//
// When the helper collects another child, it uses the child's group ID to
// find the record in this map. A start finds the same record through
// service.previous and waits on its empty channel. Once the helper knows
// the original group is gone, release removes both references and closes
// the channel to wake the start.
type processGroups map[int]*processGroup

// processGroup tracks the remaining members after the leader was collected.
type processGroup struct {
	*groupHandle
	owner *service
	empty chan struct{}
}

// A failed probe can be retried. An unavailable pidfd means the group
// must use numeric checks for the rest of its lifetime.
type fallbackKind string

const (
	pidfdUnavailable fallbackKind = "pidfd check unavailable"
	probeFailed      fallbackKind = "pidfd probe failed"
)

// groupHandle owns a descriptor for the original group when available.
// Once published, the handle and its fields are protected by services.mu.
type groupHandle struct {
	id     int
	pidfd  int    // -1 when no descriptor is available
	reason string // numeric fallback reason, empty after a successful pidfd probe
}

// numericGroup keeps the error that prevented opening a pidfd.
func numericGroup(id int, err error) *groupHandle {
	g := &groupHandle{id: id, pidfd: -1}
	g.useNumbers(pidfdUnavailable, err)
	return g
}

func (g *groupHandle) probe() error {
	return unix.PidfdSendSignal(g.pidfd, 0, nil, unix.PIDFD_SIGNAL_PROCESS_GROUP)
}

func (g *groupHandle) close() {
	if g.pidfd >= 0 {
		unix.Close(g.pidfd)
		g.pidfd = -1
	}
}

// openGroup runs under services.mu. It pins the group's identity before
// Wait4 frees the leader's number. Linux 6.9 added group scope for pidfds.
// Check support while the leader is still present, so an unavailable
// probe falls back to IDs.
func openGroup(id int) *groupHandle {
	fd, err := unix.PidfdOpen(id, 0)
	if err != nil {
		return numericGroup(id, err)
	}
	g := &groupHandle{id: id, pidfd: fd}
	g.checkSupport(g.probe())
	return g
}

// checkSupport runs before collection. ESRCH here cannot mean the group
// is empty because its leader is still present. Other temporary errors
// leave the descriptor open for the check after collection.
func (g *groupHandle) checkSupport(err error) {
	if errors.Is(err, unix.ESRCH) || probeUnavailable(err) {
		g.useNumbers(pidfdUnavailable, err)
	}
}

// An unsupported syscall, an unsupported flag or an invalid descriptor
// cannot be fixed by retrying the same probe.
func probeUnavailable(err error) bool {
	return errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.EBADF)
}

// useNumbers records why this check needs IDs. It closes the descriptor
// only if it cannot be used for future checks.
func (g *groupHandle) useNumbers(kind fallbackKind, err error) {
	if kind == pidfdUnavailable {
		g.close()
	}
	g.reason = string(kind) + ": " + err.Error()
}

// logGroupFallback runs under mu after a numeric check. The reason is
// the fallback kind and kernel error, so repeated exits on older kernels
// produce only one warning. Each timeout still reports its own cause.
func (s *services) logGroupFallback(owner *service, group *groupHandle) {
	reason := group.reason
	if reason == "" || s.reportedFallbacks[reason] {
		return
	}
	if s.reportedFallbacks == nil {
		s.reportedFallbacks = make(map[string]bool)
	}
	s.reportedFallbacks[reason] = true
	s.log("service %q: using numeric checks for process group %d: %s", owner.Name, group.id, reason)
}

// groupGone updates the group and reports any numeric fallback under mu.
func (s *services) groupGone(owner *service, group *groupHandle) bool {
	gone := group.refreshAndCheckGone()
	s.logGroupFallback(owner, group)
	return gone
}

// leaderCollected takes ownership of the pidfd and keeps it only while
// the original group may still have members.
func (s *services) leaderCollected(owner *service, group *groupHandle) {
	if s.groupGone(owner, group) {
		group.close()
		return
	}
	s.draining.remember(owner, group)
}

// memberCollected checks only the group that lost a member.
func (s *services) memberCollected(id int) {
	if group := s.draining[id]; group != nil {
		s.releaseIfGone(group.owner)
	}
}

// releaseIfGone wakes a waiting start if the previous group has emptied.
func (s *services) releaseIfGone(owner *service) {
	group := owner.previous
	if group == nil {
		return
	}
	if s.groupGone(owner, group.groupHandle) {
		s.draining.release(group)
	}
}

// releaseReusedID handles a known process ID. If this number also
// identifies a group we still track, that group must have emptied.
func (groups processGroups) releaseReusedID(pid int) {
	if old := groups[pid]; old != nil {
		groups.release(old)
	}
}

// remember indexes one record by service and group ID.
func (groups processGroups) remember(owner *service, handle *groupHandle) {
	group := &processGroup{owner: owner, groupHandle: handle, empty: make(chan struct{})}
	owner.previous = group
	groups[group.id] = group
}

// release forgets the old group and wakes its waiting start.
func (groups processGroups) release(group *processGroup) {
	group.owner.previous = nil
	delete(groups, group.id)
	group.close()
	close(group.empty)
}

// refreshAndCheckGone updates the timeout reason after collection and
// reports whether the group is empty. A failed probe can close an unusable
// descriptor. Signal zero delivers no signal.
func (g *groupHandle) refreshAndCheckGone() bool {
	if g.pidfd < 0 {
		return g.goneByNumber()
	}
	// Group scope follows the original kernel group even after its
	// leader is collected and an unrelated group takes the same number.
	return g.applyProbeResult(g.probe())
}

// applyProbeResult reports whether the group is gone, switching to
// numeric checks if the kernel can no longer probe the descriptor.
func (g *groupHandle) applyProbeResult(err error) bool {
	switch {
	case err == nil:
		g.reason = ""
		return false
	case errors.Is(err, unix.ESRCH):
		return true
	case probeUnavailable(err):
		g.useNumbers(pidfdUnavailable, err)
	default:
		// Even a permission denial can be temporary. The next check
		// still targets the original group through the same pidfd.
		g.useNumbers(probeFailed, err)
	}
	return g.goneByNumber()
}

func (g *groupHandle) goneByNumber() bool {
	// Without a usable pidfd, a replacement group whose leader has
	// also been collected is indistinguishable from the original one.
	if errors.Is(syscall.Kill(-g.id, 0), syscall.ESRCH) {
		return true
	}
	// Linux cannot reuse leader 42's ID while group 42 still exists.
	// If we can look up process 42 again after collecting the leader,
	// the original group is gone. Any new group 42 belongs to someone else.
	_, err := syscall.Getpgid(g.id)
	numberReused := err == nil
	return numberReused
}

// timeoutError distinguishes confirmed members from a numeric match
// that might refer to a different group.
func (g *groupHandle) timeoutError(wait time.Duration) error {
	if g.reason != "" {
		return fmt.Errorf("could not confirm that process group %d was empty after waiting %v: %s (numeric check only)", g.id, wait, g.reason)
	}
	return fmt.Errorf("processes of the previous run remain in process group %d after waiting %v", g.id, wait)
}
