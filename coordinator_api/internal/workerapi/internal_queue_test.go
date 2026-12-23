package workerapi

import (
	"testing"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/characteristics"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/corndogs"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/store/models"
)

// A worker never receives a coordinator background task: the queue set of
// RequestJob drops every internal queue, also one with no characteristics
// (which any worker satisfies).
func TestSatisfyingQueuesNeverIncludeInternalQueues(t *testing.T) {
	queues := []models.Queue{
		{QueueUUID: corndogs.OutboundEventsQueue},
		{QueueUUID: corndogs.InternalQueuePrefix + "other"},
		{QueueUUID: "0193a6f0-0000-7000-8000-000000000001"},
	}
	got := satisfyingQueueUUIDs(characteristics.Characteristics{}, queues)
	if len(got) != 1 || got[0] != "0193a6f0-0000-7000-8000-000000000001" {
		t.Fatalf("queue set = %v, want only the worker queue", got)
	}
	if !corndogs.IsInternalQueue(corndogs.OutboundEventsQueue) || corndogs.IsInternalQueue("reactorcide-jobs") {
		t.Fatal("IsInternalQueue classifies the wrong names")
	}
}

func TestWorkerCharacteristics_AdditionalArches(t *testing.T) {
	str := func(v string) characteristics.Value { return characteristics.StringValue(v) }
	queues := []models.Queue{
		{QueueUUID: "any", Characteristics: characteristics.Characteristics{"os": str("linux")}},
		{QueueUUID: "amd64", Characteristics: characteristics.Characteristics{"os": str("linux"), "arch": str("amd64")}},
		{QueueUUID: "arm64", Characteristics: characteristics.Characteristics{"os": str("linux"), "arch": str("arm64")}},
	}
	for _, c := range []struct {
		additional []string
		want       int
	}{{nil, 2}, {[]string{"arm64"}, 3}, {[]string{"riscv64"}, 2}} {
		chars, err := workerCharacteristics("linux", "amd64", c.additional, nil)
		if err != nil {
			t.Fatal(err)
		}
		if got := satisfyingQueueUUIDs(chars, queues); len(got) != c.want {
			t.Errorf("additional %v: queues %v, want %d", c.additional, got, c.want)
		}
	}
	if _, err := workerCharacteristics("linux", "amd64", []string{""}, nil); err == nil {
		t.Error("an empty arch must be refused")
	}
	if got := jobArch(&models.Job{Characteristics: queues[2].Characteristics}); got != "arm64" {
		t.Errorf("jobArch = %q", got)
	}
	if got := jobArch(&models.Job{Characteristics: queues[0].Characteristics}); got != "" {
		t.Errorf("jobArch of a job with no arch = %q", got)
	}
}
