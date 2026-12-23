package coordinatorworker

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/worker"
)

type archRunner struct {
	worker.JobRunner
	arch string
}

func (r *archRunner) SetDefaultArch(arch string) { r.arch = arch }

func TestAdditionalArchesNeedARunnerThatSelectsTheNode(t *testing.T) {
	cfg := Config{CoordinatorURL: "http://c", EnrollmentToken: "t", WorkerKey: "k", OS: "linux", Arch: "amd64", AdditionalArches: []string{"arm64"}, AdmissionMode: "bad"}
	run := func(r worker.JobRunner) error {
		return runLoop(t.Context(), cfg, nil, func(string) (worker.JobRunner, error) { return r, nil })
	}
	require.ErrorContains(t, run(struct{ worker.JobRunner }{}), "needs the kubernetes runtime")

	runner := &archRunner{}
	require.ErrorContains(t, run(runner), "admission", "the loop continues to the next check")
	require.Equal(t, "amd64", runner.arch)

	info, err := workerInfo(cfg)
	require.NoError(t, err)
	require.Equal(t, []string{"arm64"}, info.AdditionalArches)
	wc, err := workerCharacteristics(cfg)
	require.NoError(t, err)
	require.Equal(t, []string{"arm64"}, wc.AdditionalArches)
}
