package cmd

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/uiapi/csilapi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type scriptedCommandReader struct {
	answers []csilapi.GetPrCommandResponse // the last one repeats; an empty state is an error
	calls   int
}

func (r *scriptedCommandReader) GetPrCommand(_ context.Context, req csilapi.GetPrCommandRequest) (csilapi.GetPrCommandResponse, error) {
	i := min(r.calls, len(r.answers)-1)
	r.calls++
	if r.answers[i].State == "" {
		return csilapi.GetPrCommandResponse{}, errors.New("http 503")
	}
	return r.answers[i], nil
}

func TestAwaitPrCommand(t *testing.T) {
	old := prCommandPollInterval
	prCommandPollInterval = time.Millisecond
	t.Cleanup(func() { prCommandPollInterval = old })
	yes, id := true, "run-1"
	pending := csilapi.PrCommandResponse{Pending: &yes, CommandId: &id, Message: "still running"}
	ctx := context.Background()

	// A failed poll does not end the wait.
	reader := &scriptedCommandReader{answers: []csilapi.GetPrCommandResponse{{State: "running"}, {}, {State: "done", Message: "retried 1 jobs", RetriedJobs: []string{"j1"}}}}
	got, err := awaitPrCommand(ctx, reader, "p", pending, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, "retried 1 jobs", got.Message)
	assert.Equal(t, []string{"j1"}, got.RetriedJobs)
	assert.Nil(t, got.Pending)

	_, err = awaitPrCommand(ctx, &scriptedCommandReader{answers: []csilapi.GetPrCommandResponse{{State: "failed", Message: "not allowed"}}}, "p", pending, time.Minute)
	assert.EqualError(t, err, "not allowed")

	got, err = awaitPrCommand(ctx, &scriptedCommandReader{answers: []csilapi.GetPrCommandResponse{{State: "running"}}}, "p", pending, 20*time.Millisecond)
	require.NoError(t, err)
	assert.Equal(t, &id, got.CommandId, "the operator still gets the ID")

	reader = &scriptedCommandReader{answers: []csilapi.GetPrCommandResponse{{State: "done"}}}
	got, err = awaitPrCommand(ctx, reader, "p", csilapi.PrCommandResponse{Message: "done at once"}, time.Minute)
	require.NoError(t, err)
	assert.Equal(t, "done at once", got.Message)
	assert.Zero(t, reader.calls)
}
