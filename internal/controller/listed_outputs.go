package controller

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/objstore"
)

// maxListedOutputs caps the outputs listed for one run.
var maxListedOutputs = 1000

// listOutputsTimeout bounds the listing of one run's outputs.
const listOutputsTimeout = 10 * time.Second

// listedOutputsPrefixesSkipped are subdirectories of the outputs prefix
// that aren't workflow outputs: remote tasks' provenance records, which
// task logs name.
var listedOutputsPrefixesSkipped = []string{"provenance/"}

// listsOutputs reports whether run's outputs are the objects below its
// outputs prefix: finished Nextflow and Snakemake runs, whose engines write
// there but leave no outputs document (WDL runs have one), with their data
// still there.
func listsOutputs(run *domain.Run) bool {
	return (run.WorkflowEngine == "nextflow" || run.WorkflowEngine == "snakemake") &&
		run.State.IsTerminal() && run.DataDeletedAt == nil
}

// listOutputs returns run's outputs as a JSON object of path (relative to
// the outputs prefix) -> object URI, in path order, at most
// maxListedOutputs; nil when there are none. WES responses name the URIs
// by their run-files URLs.
func (c *RunController) listOutputs(ctx context.Context, run *domain.Run) (json.RawMessage, error) {
	layout := c.LayoutOf(run)
	var store objstore.Client = c.artifacts
	if c.runObjects != nil {
		bucket, client, err := c.runObjects.Client(ctx, run.RunID)
		if err != nil {
			return nil, err
		}
		layout.Bucket, store = bucket, client
	}
	ctx, cancel := context.WithTimeout(ctx, listOutputsTimeout)
	defer cancel()
	prefix := layout.OutputsDir(run.RunID)
	keys, err := store.ListPrefix(ctx, layout.Bucket, prefix)
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	base := layout.OutputsDirURI(run.RunID)
	outputs := map[string]string{}
	for _, key := range keys {
		rel, ok := strings.CutPrefix(key, prefix)
		if !ok || rel == "" || strings.HasSuffix(rel, "/") || skippedOutput(rel) {
			continue
		}
		if len(outputs) == maxListedOutputs {
			c.log.Warn("run outputs: more than listed", "run_id", run.RunID, "listed", maxListedOutputs)
			break
		}
		outputs[rel] = base + rel
	}
	if len(outputs) == 0 {
		return nil, nil
	}
	return json.Marshal(outputs)
}

func skippedOutput(rel string) bool {
	for _, p := range listedOutputsPrefixesSkipped {
		if strings.HasPrefix(rel, p) {
			return true
		}
	}
	return false
}
