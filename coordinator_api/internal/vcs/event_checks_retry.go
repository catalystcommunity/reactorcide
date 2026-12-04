package vcs

import (
	"context"
	"errors"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/config"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/metrics"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
)

const checksRetryMaxAge = 7 * 24 * time.Hour

var errChecksClientUnavailable = errors.New("status client unavailable")

func checksRetryLimit(event *models.CIEvent, now time.Time) string {
	if !event.ReceivedAt.IsZero() && !now.Before(event.ReceivedAt.Add(checksRetryMaxAge)) {
		return "event age limit reached"
	}
	if event.ChecksRetries >= config.EventChecksMaxRetries {
		return "retry limit reached"
	}
	return ""
}

// Provider responses can contain confidential repository data. Persist only
// a diagnostic category, never the raw response or URL.
func checksFailureReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "provider timed out"
	case errors.Is(err, context.Canceled):
		return "post cancelled"
	case errors.Is(err, errChecksClientUnavailable):
		return "status client unavailable"
	default:
		return "provider status post failed"
	}
}

func (u *JobStatusUpdater) recordChecksFailure(ctx context.Context, event *models.CIEvent, retry bool, postErr error) error {
	st, ok := u.store.(store.CIEventChecksRetryStore)
	if !ok {
		return nil
	}
	now := time.Now().UTC()
	since := now
	if event.ChecksPendingSince != nil {
		since = *event.ChecksPendingSince
	}
	if retry {
		event.ChecksRetries++
	}
	reason := checksFailureReason(postErr)
	var next *time.Time
	if stop := checksRetryLimit(event, now); stop != "" {
		reason += " (" + stop + ")"
	} else {
		delay := min(15*time.Second<<min(event.ChecksRetries, 6), 10*time.Minute)
		due := now.Add(delay)
		next = &due
	}
	return st.SaveChecksPublishFailure(ctx, event.EventID, since, event.ChecksRetries, next, reason)
}

func (u *JobStatusUpdater) stopChecksRetry(ctx context.Context, event *models.CIEvent, reason string) error {
	return u.store.(store.CIEventChecksRetryStore).SaveChecksPublishFailure(ctx, event.EventID, *event.ChecksPendingSince, event.ChecksRetries, nil, event.ChecksPublishError+" ("+reason+")")
}

// RetryEventChecks runs one bounded scan. Each candidate is checked again
// under the event and commit locks before the provider sees its status.
func (u *JobStatusUpdater) RetryEventChecks(ctx context.Context) error {
	st := u.store.(store.CIEventChecksRetryStore)
	count, err := st.CountUnpostedChecks(ctx)
	if err != nil {
		return err
	}
	metrics.UnpostedEventChecks.Set(float64(count))
	ids, err := st.DueChecksPublishRetries(ctx, time.Now().UTC(), 32)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := u.publishEventChecks(ctx, id, true); err != nil && ctx.Err() == nil {
			u.logger.WithField("event_id", id).Warn("Could not retry aggregate check publication")
		}
	}
	return nil
}

// RunChecksRetries is the callback of the coordinator lease holder.
func (u *JobStatusUpdater) RunChecksRetries(ctx context.Context) {
	defer metrics.UnpostedEventChecks.Set(0)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := u.RetryEventChecks(ctx); err != nil && ctx.Err() == nil {
			u.logger.WithError(err).Warn("Could not scan unposted event checks")
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
