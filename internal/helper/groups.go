//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"errors"
	"syscall"
)

// processGroups tracks groups that outlive their leaders. All methods run
// under services.mu. Reaping knows the group ID. A start knows the service.
// Both refer to one record, linked by remember and unlinked by release.
type processGroups map[int]*processGroup

// processGroup tracks the remaining members after the leader was collected.
type processGroup struct {
	owner *service
	id    int
	empty chan struct{}
}

// leaderCollected records a group only if it still has members.
func (groups processGroups) leaderCollected(owner *service, id int) {
	if !originalGroupGone(id) {
		groups.remember(owner, id)
	}
}

// groupBeforeCollection releases any reused ID and returns the adopted
// child's group ID while Linux still has its process table entry.
// Zero means there is no tracked group to check or the lookup failed.
func (groups processGroups) groupBeforeCollection(pid int) int {
	if len(groups) == 0 {
		return 0
	}
	groups.releaseReusedID(pid)
	id, _ := syscall.Getpgid(pid)
	return id
}

// memberCollected checks only the group that lost a member.
func (groups processGroups) memberCollected(id int) {
	if group := groups[id]; group != nil {
		groups.remaining(group.owner)
	}
}

// remaining releases an empty group and returns the group still in the
// way of a start, if any. This also covers exits we did not collect.
func (groups processGroups) remaining(owner *service) *processGroup {
	if group := owner.previous; group != nil && originalGroupGone(group.id) {
		groups.release(group)
	}
	return owner.previous
}

// releaseReusedID handles a known process ID. If this number also
// identifies a group we still track, that group must have emptied.
func (groups processGroups) releaseReusedID(pid int) {
	if old := groups[pid]; old != nil {
		groups.release(old)
	}
}

// remember indexes one record by service and group ID.
func (groups processGroups) remember(owner *service, id int) {
	group := &processGroup{owner: owner, id: id, empty: make(chan struct{})}
	owner.previous = group
	groups[id] = group
}

// release forgets the old group and wakes its waiting start.
func (groups processGroups) release(group *processGroup) {
	group.owner.previous = nil
	delete(groups, group.id)
	close(group.empty)
}

// originalGroupGone checks a group after its leader has been collected.
// A negative ID addresses a group. Signal zero asks whether it has any
// members without sending a signal. A permission error cannot establish
// that the group is empty, so in doubt we keep the start waiting.
func originalGroupGone(id int) bool {
	if errors.Is(syscall.Kill(-id, 0), syscall.ESRCH) {
		return true
	}
	// Linux cannot reuse leader 42's ID while group 42 still exists.
	// If we can look up process 42 again after collecting the leader,
	// the original group is gone. Any new group 42 belongs to someone else.
	_, err := syscall.Getpgid(id)
	numberReused := err == nil
	return numberReused
}
