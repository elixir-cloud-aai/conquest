package remote

import (
	"context"
	"fmt"
	"path"
)

type runTagsKey struct{}

// WithRunTags returns a copy of ctx that carries the WES tags of the run a
// task belongs to, for endpoints with ForwardRunTags.
func WithRunTags(ctx context.Context, tags map[string]string) context.Context {
	return context.WithValue(ctx, runTagsKey{}, tags)
}

// RunTagsFromContext returns the run tags set by WithRunTags, or nil.
func RunTagsFromContext(ctx context.Context) map[string]string {
	tags, _ := ctx.Value(runTagsKey{}).(map[string]string)
	return tags
}

func (c *EndpointConfig) validateForwardRunTags() error {
	for _, p := range c.ForwardRunTags {
		if p == "" {
			return fmt.Errorf("forward_run_tags: empty pattern")
		}
		if _, err := path.Match(p, ""); err != nil {
			return fmt.Errorf("forward_run_tags: bad pattern %q: %w", p, err)
		}
	}
	return nil
}

// forwardedRunTags returns the run tags in ctx whose keys match one of
// ForwardRunTags, except Conquest's own (conquest_*, conquest.*). nil if
// the endpoint forwards none.
func (c *EndpointConfig) forwardedRunTags(ctx context.Context) map[string]string {
	if len(c.ForwardRunTags) == 0 {
		return nil
	}
	var out map[string]string
	for k, v := range RunTagsFromContext(ctx) {
		if isConquestTag(k) || !c.forwardsRunTag(k) {
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = v
	}
	return out
}

func (c *EndpointConfig) forwardsRunTag(key string) bool {
	for _, p := range c.ForwardRunTags {
		// patterns were checked by Validate
		if ok, _ := path.Match(p, key); ok {
			return true
		}
	}
	return false
}
