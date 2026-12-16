package controller

import (
	"context"
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/anuragxxd/conquest/internal/domain"
	"github.com/anuragxxd/conquest/internal/objstore"
)

// maxListedOutputs caps the outputs listed for one run, so that a run with
// very many output files neither slows down nor bloats GetRun (a var so
// that tests can lower it).
var maxListedOutputs = 1000

// listOutputsTimeout bounds the listing of one run's outputs.
const listOutputsTimeout = 10 * time.Second

// skippedOutputPrefixes are subdirectories of the outputs prefix that
// aren't workflow outputs: remote tasks' provenance records, which task
// logs name.
var skippedOutputPrefixes = []string{"provenance/"}

// usageRecord matches remote tasks' usage records, which task logs name
// too. Only these, not all of usage/: workflows may well write outputs to a
// directory of that name.
var usageRecord = regexp.MustCompile(`^usage/[^/]+/attempt-[0-9]{3,}\.json$`)

// maxLister lists at most limit keys below a prefix that skip doesn't
// accept, in key order, and says whether there were more
// (objstore.S3Client); stores without it are listed in full.
type maxLister interface {
	ListPrefixMax(ctx context.Context, bucket, prefix string, limit int, skip func(key string) bool) ([]string, bool, error)
}

// SetServableOutputs makes listed outputs only the keys (relative to the
// run's root) that servable accepts: those the run-files route serves
// (runfiles.Servable), so responses never mix files URLs with s3:// URIs.
// Without it, every key is listed.
func (c *RunController) SetServableOutputs(servable func(rel string) bool) {
	c.servableOutputs = servable
}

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
// maxListedOutputs; nil when there are none. With SetServableOutputs, only
// keys that the run-files route serves are listed (WES responses name them
// by its URLs).
func (c *RunController) listOutputs(ctx context.Context, run *domain.Run) (json.RawMessage, error) {
	// the bound covers getting the run's client too
	ctx, cancel := context.WithTimeout(ctx, listOutputsTimeout)
	defer cancel()
	layout := c.LayoutOf(run)
	var store objstore.Client = c.artifacts
	if c.runObjects != nil {
		bucket, client, err := c.runObjects.Client(ctx, run.RunID)
		if err != nil {
			return nil, err
		}
		layout.Bucket, store = bucket, client
	}
	prefix := layout.OutputsDir(run.RunID)
	// with ListPrefixMax, task records (one or more per remote task) don't
	// count against the cap; other keys left out by the filters below can
	// make the list a little shorter than it
	var keys []string
	var more bool
	var err error
	if l, ok := store.(maxLister); ok {
		keys, more, err = l.ListPrefixMax(ctx, layout.Bucket, prefix, maxListedOutputs,
			func(key string) bool { return skippedOutput(strings.TrimPrefix(key, prefix)) })
	} else {
		keys, err = store.ListPrefix(ctx, layout.Bucket, prefix)
	}
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	base := layout.OutputsDirURI(run.RunID)
	outputs := map[string]string{}
	for _, key := range keys {
		rel, ok := strings.CutPrefix(key, prefix)
		if !ok || rel == "" || strings.HasSuffix(rel, "/") || skippedOutput(rel) ||
			(c.servableOutputs != nil && !c.servableOutputs("outputs/"+rel)) {
			continue
		}
		if len(outputs) == maxListedOutputs {
			more = true
			break
		}
		outputs[rel] = base + rel
	}
	if more {
		c.log.Info("run outputs: listed the first only", "run_id", run.RunID, "listed", len(outputs))
	}
	if len(outputs) == 0 {
		return nil, nil
	}
	return json.Marshal(outputs)
}

// skippedOutput reports whether rel, relative to the outputs prefix, lies
// below one of skippedOutputPrefixes or is a usage record.
func skippedOutput(rel string) bool {
	for _, p := range skippedOutputPrefixes {
		if strings.HasPrefix(rel, p) {
			return true
		}
	}
	return usageRecord.MatchString(rel)
}
