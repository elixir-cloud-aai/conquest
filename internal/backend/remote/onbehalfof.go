package remote

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strings"
)

// maxSubjectLen is the longest subject a gateway is sent: proTES refuses
// longer users (1024 characters, which are bytes in ASCII).
const maxSubjectLen = 1024

// onBehalfOfName is an HTTP header name (RFC 9110 token) without "_",
// which the character class leaves out on purpose: servers behind
// CGI/WSGI-style gateways can't tell "_" from "-" and drop such headers,
// so proTES refuses them.
var onBehalfOfName = regexp.MustCompile("^[!#$%&'*+.^`|~0-9A-Za-z-]+$")

// setByConquest reports whether Conquest sets the header itself on
// requests to endpoints, so that configuration must not set it (do
// overwrites Accept, Content-Type, Via and Authorization).
func setByConquest(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "host", "content-length", "content-type", "via", "connection", "transfer-encoding", "accept":
		return true
	}
	return false
}

type runOwnerKey struct{}

// WithRunOwner returns a copy of ctx that carries the owner of the run a
// task belongs to ("<issuer>|<subject>", see package ownership), for
// endpoints with OnBehalfOfHeader. It does not scope repository reads, as
// an ownership context does.
func WithRunOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, runOwnerKey{}, owner)
}

// RunOwnerFromContext returns the run owner set by WithRunOwner, or "".
func RunOwnerFromContext(ctx context.Context) string {
	owner, _ := ctx.Value(runOwnerKey{}).(string)
	return owner
}

func (c *EndpointConfig) validateOnBehalfOfHeader() error {
	name := c.OnBehalfOfHeader
	if name == "" {
		if c.OnBehalfOfIssuer != "" {
			return fmt.Errorf("on_behalf_of_issuer needs on_behalf_of_header")
		}
		return nil
	}
	if c.OnBehalfOfIssuer == "" || strings.Contains(c.OnBehalfOfIssuer, "|") ||
		strings.TrimSpace(c.OnBehalfOfIssuer) != c.OnBehalfOfIssuer {
		return fmt.Errorf("on_behalf_of_header needs on_behalf_of_issuer: the issuer whose subjects the endpoint takes, without \"|\" or surrounding spaces")
	}
	if !onBehalfOfName.MatchString(name) {
		return fmt.Errorf("on_behalf_of_header %q must be an HTTP header name without \"_\"", name)
	}
	if setByConquest(name) {
		return fmt.Errorf("on_behalf_of_header %q is set by Conquest", name)
	}
	for k := range c.Headers {
		if strings.EqualFold(k, name) {
			return fmt.Errorf("on_behalf_of_header %q is also in headers", name)
		}
	}
	return nil
}

// onBehalfOf returns the header that names the run owner on task
// creation, or nil if the endpoint doesn't name owners or the context
// carries none. ok is false if there is an owner that can't be named: at
// another issuer than OnBehalfOfIssuer, or with a subject the endpoint
// would refuse.
func (c *EndpointConfig) onBehalfOf(ctx context.Context) (header http.Header, ok bool) {
	owner := RunOwnerFromContext(ctx)
	if c.OnBehalfOfHeader == "" || owner == "" {
		return nil, true
	}
	issuer, subject, valid := ownerSubject(owner)
	if !valid || issuer != c.OnBehalfOfIssuer {
		return nil, false
	}
	header = http.Header{}
	header.Set(c.OnBehalfOfHeader, subject)
	return header, true
}

// ownerSubject splits an owner "<issuer>|<subject>" at the first "|"
// (issuers are URLs, which have no "|"; subjects may have one). valid is
// false without "|", and for subjects a gateway would refuse:
// empty, over maxSubjectLen bytes, with characters other than printable
// ASCII, or with surrounding spaces.
func ownerSubject(owner string) (issuer, subject string, valid bool) {
	issuer, subject, found := strings.Cut(owner, "|")
	if !found || subject == "" || len(subject) > maxSubjectLen ||
		subject[0] == ' ' || subject[len(subject)-1] == ' ' {
		return "", "", false
	}
	for i := 0; i < len(subject); i++ {
		if subject[i] < 0x20 || subject[i] > 0x7e {
			return "", "", false
		}
	}
	return issuer, subject, true
}
