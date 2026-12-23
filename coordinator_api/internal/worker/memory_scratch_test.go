package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/resources"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestKubernetesMemoryScratch(t *testing.T) {
	clientset := fake.NewSimpleClientset()
	runner := &KubernetesRunner{clientset: clientset, namespace: "reactorcide", serviceAccount: "default", dindImage: "docker:27-dind"}
	config := &JobConfig{JobID: "scratch", Image: "reactorcide/runnerbase:test", Command: []string{"true"}, Env: map[string]string{},
		WorkingDir: "/job", MemoryLimit: "24Gi"}
	lines, err := PrepareMemoryScratch(runner, config, []resources.MemoryScratch{{Path: "/scratch/target", Size: "12Gi"}, {Path: "/job", Size: "2Gi"}}, nil)
	require.NoError(t, err)
	require.Contains(t, lines[0], "/scratch/target is in memory (limit 12Gi)")
	require.Empty(t, config.ExtraMounts)
	_, err = runner.SpawnJob(context.Background(), config)
	require.NoError(t, err)

	jobs, err := clientset.BatchV1().Jobs("reactorcide").List(context.Background(), metav1.ListOptions{})
	require.NoError(t, err)
	require.Len(t, jobs.Items, 1)
	pod := jobs.Items[0].Spec.Template.Spec
	volumes := map[string]*corev1.EmptyDirVolumeSource{}
	for _, volume := range pod.Volumes {
		volumes[volume.Name] = volume.EmptyDir
	}
	mounts := map[string]string{}
	for _, mount := range pod.Containers[0].VolumeMounts {
		require.NotContains(t, mounts, mount.MountPath, "one mount for each path")
		mounts[mount.MountPath] = mount.Name
	}
	for path, size := range map[string]string{"/scratch/target": "12Gi", "/job": "2Gi"} {
		volume := volumes[mounts[path]]
		require.NotNil(t, volume, path)
		require.Equal(t, corev1.StorageMediumMemory, volume.Medium, path)
		require.Zero(t, volume.SizeLimit.Cmp(resource.MustParse(size)), path)
	}
	require.Equal(t, corev1.StorageMediumDefault, volumes["workspace"].Medium, "only the named paths are in memory")
}

func TestMemoryScratch_DiskFallback(t *testing.T) {
	workspace := t.TempDir()
	config := &JobConfig{WorkspaceDir: workspace, ExtraMounts: []string{"/tmp/home:/home/runner"}}
	made := []string{}
	lines, err := PrepareMemoryScratch(&DockerRunner{}, config, []resources.MemoryScratch{
		{Path: "/scratch/target", Size: "12Gi"}, {Path: "/job", Size: "1Gi"}, {Path: "/home/runner", Size: "1Gi"}},
		func(dir string) error { made = append(made, dir); return nil })
	require.NoError(t, err)
	require.Len(t, lines, 3)
	for _, line := range lines {
		require.True(t, strings.Contains(line, "is on disk"), line)
	}
	dir := filepath.Join(workspace, memoryScratchDir, "0")
	require.Equal(t, []string{dir}, made)
	require.Equal(t, []string{"/tmp/home:/home/runner", dir + ":/scratch/target"}, config.ExtraMounts)
	info, err := os.Stat(dir)
	require.NoError(t, err)
	require.True(t, info.IsDir())
	require.Empty(t, config.MemoryScratch)
}
