package tasks

import (
	"slices"
	"time"

	"dashboard/internal/taskwarrior"
)

// Missed are a repeating task's pending copies (of parent) that were due before today, oldest first.
func Missed(pending []taskwarrior.Task, parent string, now time.Time) []taskwarrior.Task {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
	var missed []taskwarrior.Task
	for _, task := range pending {
		if due, ok := task.DueTime(); ok && parent != "" && task.Parent() == parent && due.Before(today) {
			missed = append(missed, task)
		}
	}
	slices.SortFunc(missed, func(a, b taskwarrior.Task) int {
		dueA, _ := a.DueTime()
		dueB, _ := b.DueTime()
		return dueA.Compare(dueB)
	})
	return missed
}
