package resources

import (
	"fmt"
	"path"
	"strings"
)

// MemoryScratch is one scratch directory of a job that is in memory.
type MemoryScratch struct {
	// Path is the absolute path in the job container.
	Path string `json:"path"`
	// Size is the largest size, in the memory grammar ("12Gi").
	Size string `json:"size"`
}

// maxMemoryScratch limits the number of memory-backed directories of a job.
const maxMemoryScratch = 8

// scratchWorkspace is the job workspace. It can be in memory as a whole.
const scratchWorkspace = "/job"

// scratchReserved are the paths that a scratch directory must not cover or
// be in: the system directories of the job container.
var scratchReserved = []string{"/bin", "/boot", "/dev", "/etc", "/lib", "/lib64", "/proc", "/run", "/sbin", "/sys", "/usr", "/var/run"}

// ParseMemoryScratch reads the optional `memory_scratch` part of a
// `resources` block:
//
//	resources:
//	  memory:
//	    limit: "24Gi"
//	  memory_scratch:
//	    - path: /scratch/target
//	      size: "12Gi"
//
// The files in these directories use the memory of the job, so they count
// against resources.memory.limit, which is necessary here. Kubernetes places
// the job only on a node that has that memory. The path /job puts the
// workspace in memory.
func ParseMemoryScratch(raw map[string]any) ([]MemoryScratch, error) {
	value, ok := raw["memory_scratch"]
	if !ok || value == nil {
		return nil, nil
	}
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("resources.memory_scratch must be a list of maps with \"path\" and \"size\"")
	}
	scratch := make([]MemoryScratch, 0, len(items))
	for i, item := range items {
		name := fmt.Sprintf("resources.memory_scratch[%d]", i)
		fields, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s must be a map with \"path\" and \"size\"", name)
		}
		for key := range fields {
			if key != "path" && key != "size" {
				return nil, fmt.Errorf("%s: unknown field %q (only \"path\" and \"size\" are supported)", name, key)
			}
		}
		dir, _ := fields["path"].(string)
		if fields["size"] == nil {
			return nil, fmt.Errorf("%s.size is required", name)
		}
		size, err := parseQuantityField(name+".size", fields["size"], ParseMemory)
		if err != nil {
			return nil, err
		}
		scratch = append(scratch, MemoryScratch{Path: strings.TrimSpace(dir), Size: size})
	}
	_, _, memoryLimit, err := ParseResources(raw)
	if err != nil {
		return nil, err
	}
	if len(scratch) > 0 && memoryLimit == "" {
		return nil, fmt.Errorf("resources.memory_scratch needs resources.memory.limit: the scratch directories use the memory of the job")
	}
	if err := CheckMemoryScratch(scratch, memoryLimit); err != nil {
		return nil, err
	}
	return scratch, nil
}

// CheckMemoryScratch validates the directories and makes sure that they leave
// memory for the processes of the job. An empty memoryLimit is no limit.
func CheckMemoryScratch(scratch []MemoryScratch, memoryLimit string) error {
	if len(scratch) == 0 {
		return nil
	}
	if len(scratch) > maxMemoryScratch {
		return fmt.Errorf("resources.memory_scratch has %d directories; the maximum is %d", len(scratch), maxMemoryScratch)
	}
	var total int64
	for i, item := range scratch {
		if err := checkScratchPath(item.Path); err != nil {
			return err
		}
		for _, other := range scratch[:i] {
			if pathContains(item.Path, other.Path) || pathContains(other.Path, item.Path) {
				return fmt.Errorf("resources.memory_scratch: %s and %s overlap", other.Path, item.Path)
			}
		}
		size, err := MemoryBytes(item.Size)
		if err != nil {
			return fmt.Errorf("resources.memory_scratch: size of %s: %w", item.Path, err)
		}
		if size <= 0 {
			return fmt.Errorf("resources.memory_scratch: size of %s must be more than 0", item.Path)
		}
		if total += size; total < 0 {
			return fmt.Errorf("resources.memory_scratch: the sizes are too large")
		}
	}
	if memoryLimit == "" {
		return nil
	}
	limit, err := MemoryBytes(memoryLimit)
	if err != nil {
		return fmt.Errorf("resources.memory.limit: %w", err)
	}
	if total >= limit {
		return fmt.Errorf("resources.memory_scratch: the total size must be less than the memory limit %s, which also holds the memory of the processes", memoryLimit)
	}
	return nil
}

func checkScratchPath(dir string) error {
	if !strings.HasPrefix(dir, "/") || path.Clean(dir) != dir || dir == "/" || strings.ContainsAny(dir, ":,\x00\n") {
		return fmt.Errorf("resources.memory_scratch: path %q must be a clean absolute path, for example /scratch/target", dir)
	}
	// A mount in the workspace is there before the checkout, and git does not
	// clone into a directory that is not empty.
	if dir != scratchWorkspace && pathContains(scratchWorkspace, dir) {
		return fmt.Errorf("resources.memory_scratch: path %q is in the workspace; use /job for the full workspace, or a path outside it", dir)
	}
	for _, reserved := range scratchReserved {
		if pathContains(reserved, dir) || pathContains(dir, reserved) {
			return fmt.Errorf("resources.memory_scratch: path %q is a system directory", dir)
		}
	}
	return nil
}

// pathContains reports whether child is parent or is in parent.
func pathContains(parent, child string) bool {
	return child == parent || strings.HasPrefix(child, parent+"/")
}
