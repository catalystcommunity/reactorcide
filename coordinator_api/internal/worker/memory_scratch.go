package worker

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/resources"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// MemoryScratchRunner marks a runner that can put the scratch directories of
// a job in memory (JobConfig.MemoryScratch). The other runners use disk.
type MemoryScratchRunner interface {
	SupportsMemoryScratch() bool
}

// SupportsMemoryScratch reports that a pod gets a tmpfs for each directory.
func (kr *KubernetesRunner) SupportsMemoryScratch() bool { return true }

// memoryScratchDir is the directory in the workspace that holds the disk
// directories of a runner with no memory-backed scratch.
const memoryScratchDir = ".reactorcide-scratch"

// PrepareMemoryScratch gives the job its scratch directories and returns the
// lines for the job log that say where they are. A runner that supports it
// gets config.MemoryScratch. For another container runner each directory is a
// directory of the workspace on disk, mounted at the same path, so the job
// needs no change. makeWritable gives a directory to the job user.
func PrepareMemoryScratch(runner JobRunner, config *JobConfig, scratch []resources.MemoryScratch, makeWritable func(dir string) error) ([]string, error) {
	if len(scratch) == 0 {
		return nil, nil
	}
	if supported, ok := runner.(MemoryScratchRunner); ok && supported.SupportsMemoryScratch() {
		config.MemoryScratch = scratch
		lines := make([]string, 0, len(scratch))
		for _, item := range scratch {
			lines = append(lines, fmt.Sprintf("memory scratch: %s is in memory (limit %s)", item.Path, item.Size))
		}
		return lines, nil
	}
	if marker, ok := runner.(NoHostWorkspace); ok && marker.NoHostWorkspace() {
		lines := make([]string, 0, len(scratch))
		for _, item := range scratch {
			lines = append(lines, fmt.Sprintf("memory scratch: %s is on the VM disk, not in memory; the job must make the directory", item.Path))
		}
		return lines, nil
	}
	mounted := map[string]bool{"/job": true}
	for _, mount := range config.ExtraMounts {
		if parts := strings.Split(mount, ":"); len(parts) >= 2 {
			mounted[parts[1]] = true
		}
	}
	lines := make([]string, 0, len(scratch))
	for i, item := range scratch {
		lines = append(lines, fmt.Sprintf("memory scratch: %s is on disk, because this runner has no memory-backed scratch", item.Path))
		if mounted[item.Path] {
			continue
		}
		dir := filepath.Join(config.WorkspaceDir, memoryScratchDir, strconv.Itoa(i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create the scratch directory of %s: %w", item.Path, err)
		}
		if err := makeWritable(dir); err != nil {
			return nil, fmt.Errorf("prepare the scratch directory of %s: %w", item.Path, err)
		}
		config.ExtraMounts = append(config.ExtraMounts, dir+":"+item.Path)
	}
	return lines, nil
}

// applyMemoryScratch puts each scratch directory of the job on a tmpfs with a
// size limit. A path that already is an emptyDir mount of the job container
// (/job, /workspace, /home/runner) keeps its volume, which moves to memory, so
// the init container and the output reader still share it. The kernel counts
// the files as memory of the job, so they are in its memory limit.
func applyMemoryScratch(podSpec *corev1.PodSpec, scratch []resources.MemoryScratch) error {
	if len(scratch) == 0 {
		return nil
	}
	job := &podSpec.Containers[0]
	for i, item := range scratch {
		bytes, err := resources.MemoryBytes(item.Size)
		if err != nil {
			return fmt.Errorf("size of memory scratch %s: %w", item.Path, err)
		}
		source := &corev1.EmptyDirVolumeSource{Medium: corev1.StorageMediumMemory, SizeLimit: resource.NewQuantity(bytes, resource.BinarySI)}
		if name := mountedVolume(job, item.Path); name != "" {
			replaced := false
			for v := range podSpec.Volumes {
				if podSpec.Volumes[v].Name == name && podSpec.Volumes[v].EmptyDir != nil {
					podSpec.Volumes[v].EmptyDir = source
					replaced = true
				}
			}
			if !replaced {
				return fmt.Errorf("memory scratch %s: the path is already a mount of the job", item.Path)
			}
			continue
		}
		name := fmt.Sprintf("memory-scratch-%d", i)
		podSpec.Volumes = append(podSpec.Volumes, corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: source}})
		job.VolumeMounts = append(job.VolumeMounts, corev1.VolumeMount{Name: name, MountPath: item.Path})
	}
	return nil
}

func mountedVolume(container *corev1.Container, path string) string {
	for _, mount := range container.VolumeMounts {
		if mount.MountPath == path {
			return mount.Name
		}
	}
	return ""
}
