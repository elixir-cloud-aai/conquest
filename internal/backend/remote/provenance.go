package remote

import (
	"context"
	"net/http"
	"net/url"
	"strings"
)

// Provenance reads a remote task's provenance record, GET
// <URL>/tasks/<id>/provenance with the endpoint's credentials (a proTES
// extension of TES; other implementations answer 404 or 501). It returns
// the response body and status; err only when no response arrived.
func (b *Backend) Provenance(ctx context.Context, remoteTaskID string) ([]byte, int, error) {
	return b.record(ctx, remoteTaskID, "provenance")
}

// Usage reads the record of the resources that a remote task used, GET
// <URL>/tasks/<id>/usage, as Provenance does.
func (b *Backend) Usage(ctx context.Context, remoteTaskID string) ([]byte, int, error) {
	return b.record(ctx, remoteTaskID, "usage")
}

// record reads <URL>/tasks/<id>/<name>.
func (b *Backend) record(ctx context.Context, remoteTaskID, name string) ([]byte, int, error) {
	resp, err := b.do(ctx, http.MethodGet, "/tasks/"+url.PathEscape(remoteTaskID)+"/"+name, nil, nil)
	if err != nil {
		return nil, 0, err
	}
	return resp.body, resp.status, nil
}

// TaskURL returns the endpoint's URL of a remote task, <URL>/tasks/<id>,
// without user info, query or fragment, so that it never carries
// credentials.
func (b *Backend) TaskURL(remoteTaskID string) string {
	base := b.cfg.URL
	if u, err := url.Parse(base); err == nil {
		u.User, u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = nil, "", "", "", false
		base = u.String()
	}
	return strings.TrimSuffix(base, "/") + "/tasks/" + url.PathEscape(remoteTaskID)
}
