package workerapi

import (
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/resources"
	"github.com/catalystcommunity/reactorcide/coordinator_api/internal/workerapi/csilapi"
)

// memoryScratchToWire is nil for a job with no memory-backed scratch.
func memoryScratchToWire(scratch []resources.MemoryScratch) []csilapi.MemoryScratch {
	var wire []csilapi.MemoryScratch
	for _, item := range scratch {
		wire = append(wire, csilapi.MemoryScratch{Path: item.Path, Size: item.Size})
	}
	return wire
}
