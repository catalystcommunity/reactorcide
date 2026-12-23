package coordinatorworker

import (
	"strings"
	"testing"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/workerclient/csilapi"
	"github.com/stretchr/testify/require"
)

type memoryRunner struct{ *fakeRunner }

func (memoryRunner) SupportsMemoryScratch() bool { return true }

// The job gets its scratch path on every runner, and the job log says where
// the path is.
func TestRunLease_MemoryScratch(t *testing.T) {
	lease := csilapi.Lease{LeaseId: "l", JobId: "j", RunAsUser: "1001", Resources: csilapi.Resources{MemoryLimit: "24Gi",
		MemoryScratch: []csilapi.MemoryScratch{{Path: "/scratch/target", Size: "12Gi"}}}}
	log := func(c *fakeClient) string {
		var out strings.Builder
		for _, call := range c.snapshotAppendLogs() {
			out.WriteString(call.Chunk)
		}
		return out.String()
	}
	cfg := testConfig()
	cfg.DataDir = t.TempDir()

	client, disk := &fakeClient{}, &fakeRunner{}
	runLease(client, disk, lease, newLeaseTracker(), cfg)
	calls := disk.snapshotSpawnCalls()
	require.Len(t, calls, 1)
	require.Empty(t, calls[0].MemoryScratch)
	require.Contains(t, strings.Join(calls[0].ExtraMounts, " "), ":/scratch/target")

	inner := &fakeRunner{}
	runLease(&fakeClient{}, memoryRunner{inner}, lease, newLeaseTracker(), cfg)
	calls = inner.snapshotSpawnCalls()
	require.Len(t, calls, 1)
	require.Len(t, calls[0].MemoryScratch, 1)
	require.Equal(t, "12Gi", calls[0].MemoryScratch[0].Size)
	require.Empty(t, calls[0].ExtraMounts)

	require.Contains(t, log(client), "/scratch/target is on disk")
}
