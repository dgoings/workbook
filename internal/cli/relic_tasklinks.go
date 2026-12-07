package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/dgoings/workbook/internal/core"
	"github.com/dgoings/workbook/internal/projection"
)

// runRelicListLinkedTo is relic list --linked-to: the relics that link to a
// task, a relic or a part of one, each with its links to it. A relic the
// index cannot read is a warning, on stderr or in the envelope.
func runRelicListLinkedTo(
	ctx context.Context,
	service core.RelicService,
	target string,
	filter core.RelicListFilter,
	jsonMode bool,
	stdout, stderr io.Writer,
) error {
	if err := checkRelicUpdateID("--linked-to", target); err != nil {
		return err
	}
	summaries, warnings, err := service.LinkedTo(ctx, target, filter)
	if err != nil {
		return err
	}
	if !core.IsRelicAddress(target) {
		damaged, err := damagedTaskWarnings(ctx, service.Tasks, service.Config)
		if err != nil {
			return err
		}
		warnings = append(warnings, damaged...)
	}
	if jsonMode {
		writeResultWithWarnings(stdout, "relic list", summaries, warnings)
		return nil
	}
	writeRelicList(stdout, summaries, core.IsRelicAddress(target))
	writeWarnings(stderr, warnings)
	return nil
}

// writeRelicLinkMatches prints, under a relic's line, each of its links to
// what relic list --linked-to asked about: the link, the part it is from or
// "relic", and its relationship; for a link to a relic, the part it points at
// or "relic"; then its pointer when it has one. A line ends with relicMark of
// the listed relic.
func writeRelicLinkMatches(stdout io.Writer, relic core.RelicSummary, toRelic bool) {
	for _, match := range relic.LinkedBy {
		from := match.Part
		if from == "" {
			from = "relic"
		}
		fmt.Fprintf(stdout, "\t%s\t%s\t%s", singleLine(match.Link), singleLine(from), singleLine(match.Rel))
		if toRelic {
			to := match.ToPart
			if to == "" {
				to = "relic"
			}
			fmt.Fprintf(stdout, "\t%s", singleLine(to))
		}
		if match.Pointer != nil {
			fmt.Fprintf(stdout, "\t%s", singleLine(string(match.Pointer)))
		}
		fmt.Fprintln(stdout, relicMark(relic.Retired, relic.Deleted, core.RelicLinkRemovedAt(relic, match.Dropped)))
	}
}

// taskRelicLinks reads the links relics have to a task, for workbook show,
// through the relic index on the store the task was read from. It never
// fails the show: a relic, or every relic, that cannot be read is a warning.
// Only the caller's own cancellation is returned. A task not read from a
// store has no relic index to ask, which is a warning too, so links are never
// left out without one.
func taskRelicLinks(ctx context.Context, service core.Service, taskID string) ([]core.TaskRelicLink, []core.Warning, error) {
	store, ok := service.Reader.(*projection.Store)
	if !ok {
		return nil, []core.Warning{{
			Code:    core.WarningRelicLinksUnread,
			Message: "relics cannot be read, so their links are not listed: the task was not read from the local index",
		}}, nil
	}
	// A task command judges no relic and reads no schema.
	index := store.RelicReaderForTasks()
	relics := core.RelicService{Config: service.Config, Keys: service.Keys, Reader: index, Links: index}
	// A retired relic is listed, and marked: it still links to the task.
	summaries, warnings, err := relics.LinkedToTask(ctx, taskID, core.RelicListFilter{IncludeRetired: true})
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, []core.Warning{{
			Code:    core.WarningRelicLinksUnread,
			Message: "relics cannot be read, so their links are not listed: " + singleLine(err.Error()) + "; run `workbook validate`",
		}}, nil
	}
	return core.TaskRelicLinks(summaries), warnings, nil
}

// writeShowRelics prints the links relics have to the task, after its thread,
// and nothing when there are none: a blank line, Relics:, and one line per
// link with the relic, or the relic and its part, the relationship and the
// relic's title. The relic or part is followed by relicMark of the relic.
func writeShowRelics(output io.Writer, links []core.TaskRelicLink) {
	if len(links) == 0 {
		return
	}
	fmt.Fprintln(output)
	fmt.Fprintln(output, "Relics:")
	for _, link := range links {
		address := link.Relic
		if link.Part != "" {
			address += "#" + link.Part
		}
		fmt.Fprintf(output, "\t%s%s\t%s\t%s\n", singleLine(address),
			relicMark(link.Retired, link.Deleted, link.RemovedAt), singleLine(link.Rel), singleLine(link.Title))
	}
}
