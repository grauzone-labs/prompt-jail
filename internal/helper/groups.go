//go:build linux && !android && (amd64 || arm64)

package helper

import (
	"errors"
	"syscall"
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

// memberCollected checks only the group that lost a member.
func (groups processGroups) memberCollected(id int) {
	if group := groups[id]; group != nil {
		groups.releaseIfGone(group.owner)
	}
}

// releaseIfGone wakes a waiting start if the previous group has emptied.
func (groups processGroups) releaseIfGone(owner *service) {
	if group := owner.previous; group != nil && originalGroupGone(group.id) {
		groups.release(group)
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
