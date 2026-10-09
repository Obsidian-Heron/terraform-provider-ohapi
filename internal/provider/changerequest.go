package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Obsidian-Heron/terraform-provider-ohapi/internal/client"
)

// pollInterval is how often a queued change request is checked. A variable so tests can shrink it.
var pollInterval = 5 * time.Second

// notApplied means the write is queued and has not been applied: the timeout is 0, or it elapsed.
type notApplied struct{ ID string }

func (n *notApplied) Error() string {
	return "change request " + n.ID + " is awaiting approval"
}

// handlePending decides what a 202 means. nil means the change request was APPLIED and the caller
// continues as if the write had answered 200. *notApplied means it is still queued. Any other
// error is final: REJECTED, CANCELLED, an unknown status, or a failed poll. There is no
// keep-polling default for an unknown status.
func handlePending(ctx context.Context, c *client.Client, p *client.Pending, timeout time.Duration) error {
	if timeout <= 0 {
		return &notApplied{ID: p.ChangeRequestID}
	}
	deadline := time.Now().Add(timeout)
	for {
		cr, err := c.GetChangeRequest(ctx, p.ChangeRequestID)
		if err != nil {
			return err
		}
		switch cr.Status {
		case "APPLIED":
			return nil
		case "PENDING":
		case "REJECTED", "CANCELLED":
			return fmt.Errorf("change request %s was %s%s", p.ChangeRequestID, strings.ToLower(cr.Status), noteSuffix(cr.Note))
		default:
			return fmt.Errorf("change request %s has an unexpected status %q", p.ChangeRequestID, cr.Status)
		}
		if time.Now().Add(pollInterval).After(deadline) {
			return &notApplied{ID: p.ChangeRequestID}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

func noteSuffix(note *string) string {
	if note == nil || strings.TrimSpace(*note) == "" {
		return ""
	}
	return ": " + *note
}

const doNotReapply = "While it is PENDING, do not apply again: a re-apply files a new request and, if you are an admin, cancels this one."

func createQueuedMessage(id string) string {
	return "ohapi queued this create for approval (change request " + id + "). A second admin must approve it in the dashboard. " +
		doNotReapply + " Once the dashboard shows APPLIED, import it: `terraform import ohapi_secret.<name> <project>:<env>:<KEY>`; " +
		"the first apply after import re-sends the value and is queued once more."
}

func updateQueuedMessage(id string) string {
	return "ohapi queued this change for approval (change request " + id + "). A second admin must approve it in the dashboard. " +
		doNotReapply + " After approval, `terraform apply` confirms convergence with no changes."
}

func deleteQueuedMessage(id string) string {
	return "ohapi queued this delete for approval (change request " + id + "). A second admin must approve it in the dashboard. " + doNotReapply
}
