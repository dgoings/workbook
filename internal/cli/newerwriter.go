package cli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/dgoings/workbook/internal/core"
)

// newerWriterNamedLimit bounds how many task IDs one advisory spells out.
//
// The advisory exists to be acted on, and the action is the same however many
// tasks are involved: upgrade. Naming three and counting the rest keeps the
// line readable on a project where somebody upgraded and then wrote to
// everything, without hiding which tasks to look at on the ordinary project
// where it is one or two.
const newerWriterNamedLimit = 3

// newerWriterWarnings reports tasks in this answer whose history was written by
// a newer Workbook.
//
// It is a warning rather than a refusal because the read succeeded and the
// values shown are the ones their author wrote — every read serves a task from
// its stored checkpoint, so a checkpoint a newer build wrote is still that
// build's account of the task. What the reader cannot see in the answer is the
// consequence, so the message says it: this build will refuse to change these
// tasks until it is upgraded.
func newerWriterWarnings(tasks []core.Task) []core.Warning {
	var affected []string
	for _, task := range tasks {
		if task.NewerWriter {
			affected = append(affected, task.ID)
		}
	}
	if len(affected) == 0 {
		return nil
	}
	sort.Strings(affected)
	subject, pronoun := "they", "them"
	if len(affected) == 1 {
		subject, pronoun = "it", "it"
	}
	return []core.Warning{{
		Code: core.WarningNewerWriter,
		Message: fmt.Sprintf(
			"%s written by a newer workbook; %s %s shown from the stored checkpoint, and changing %s "+
				"is refused until workbook is upgraded",
			describeNewerWriterTasks(affected),
			subject, pluralIs(len(affected)), pronoun,
		),
	}}
}

// newerWriterTaskWarnings is the single-task form, for the surfaces that answer
// about one task rather than a list.
func newerWriterTaskWarnings(task core.Task) []core.Warning {
	return newerWriterWarnings([]core.Task{task})
}

// newerWriterRelicWarnings reports relics in this answer whose tip a newer
// Workbook wrote, as newerWriterWarnings does for tasks: the read succeeded,
// and changing them is refused until this build is upgraded.
func newerWriterRelicWarnings(relicIDs []string) []core.Warning {
	if len(relicIDs) == 0 {
		return nil
	}
	affected := append([]string(nil), relicIDs...)
	sort.Strings(affected)
	subject, pronoun := "they", "them"
	if len(affected) == 1 {
		subject, pronoun = "it", "it"
	}
	return []core.Warning{{
		Code: core.WarningNewerWriter,
		Message: fmt.Sprintf(
			"%s written by a newer workbook; %s %s shown from %s stored state, and changing %s "+
				"is refused until workbook is upgraded",
			describeNewerWriterRecords("relic", affected),
			subject, pluralIs(len(affected)), possessive(len(affected)), pronoun,
		),
	}}
}

// unreadRelicWarnings is the one warning relic list gives for the relics it
// could not read, in relic ID order: each by ID up to newerWriterNamedLimit,
// and past it the count and the first few. It never names or counts the
// relics that were listed.
func unreadRelicWarnings(relicIDs []string) []core.Warning {
	if len(relicIDs) == 0 {
		return nil
	}
	affected := append([]string(nil), relicIDs...)
	sort.Strings(affected)
	subject := "they"
	if len(affected) == 1 {
		subject = "it"
	}
	return []core.Warning{{
		Code: core.WarningRelicUnread,
		Message: fmt.Sprintf("%s not listed: %s cannot be read; run `workbook validate` for details",
			describeNewerWriterRecords("relic", affected), subject),
	}}
}

func possessive(count int) string {
	if count == 1 {
		return "its"
	}
	return "their"
}

// describeNewerWriterTasks names the tasks and agrees with itself, because this
// message is read by people rather than parsed.
func describeNewerWriterTasks(ids []string) string {
	return describeNewerWriterRecords("task", ids)
}

// describeNewerWriterRecords names the records, tasks or relics, as
// describeNewerWriterTasks does.
func describeNewerWriterRecords(noun string, ids []string) string {
	switch {
	case len(ids) == 1:
		return noun + " " + ids[0] + " was"
	case len(ids) <= newerWriterNamedLimit:
		return noun + "s " + strings.Join(ids, ", ") + " were"
	default:
		return fmt.Sprintf("%d %ss, including %s, were",
			len(ids), noun, strings.Join(ids[:newerWriterNamedLimit], ", "))
	}
}

func pluralIs(count int) string {
	if count == 1 {
		return "is"
	}
	return "are"
}
