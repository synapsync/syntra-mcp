package contentintegrity

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	v1 "syntra.local/mcp/gen/syntra/v1"
	"syntra.local/mcp/internal/contentintegrity/actionable"
)

var ErrWire = errors.New("invalid authored content request")
var ErrIntegrity = errors.New("authored content integrity mismatch")
var canonicalID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func invalidField(field string) error { return fmt.Errorf("%w: invalid or missing %s", ErrWire, field) }

func validID(s string) bool {
	return canonicalID.MatchString(s) && s != "00000000-0000-0000-0000-000000000000"
}
func validRevision(s string) bool {
	b, e := base64.RawURLEncoding.DecodeString(s)
	return e == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == s
}

// Reject future collections until the adapter deliberately supports them.
func descriptorList(f protoreflect.FieldDescriptor) bool {
	return f.FullName() == "syntra.v1.AuthoredContent.attachments"
}

func noUnknown(m proto.Message) bool {
	if m == nil || !m.ProtoReflect().IsValid() {
		return false
	}
	r := m.ProtoReflect()
	if len(r.GetUnknown()) != 0 {
		return false
	}
	ok := true
	r.Range(func(f protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		// Only recipient sets and ordered authored attachment descriptors are supported collections.
		if f.IsMap() || (f.IsList() && f.Kind() != protoreflect.StringKind && !descriptorList(f)) {
			ok = false
			return false
		}
		if f.IsList() {
			if descriptorList(f) {
				for i := 0; i < v.List().Len(); i++ {
					if !noUnknown(v.List().Get(i).Message().Interface()) {
						ok = false
						return false
					}
				}
			}
			return true
		}
		if f.Kind() == protoreflect.MessageKind {
			ok = noUnknown(v.Message().Interface())
		}
		return ok
	})
	return ok
}

// FromProto adapts typed oneof/presence without altering the frozen encoder.
// IDs gain domain syntax here; current membership/reference checks are separate.
func FromProto(m *v1.AuthoredContent) (Content, error) {
	if m == nil || !noUnknown(m) {
		return Content{}, ErrWire
	}
	c := Content{FormatVersion: m.FormatVersion, ExpectedAuthorUserID: m.ExpectedAuthorUserId, WorkspaceID: m.WorkspaceId, ProjectID: m.ProjectId, ExistingThreadID: m.ExistingThreadId, Title: m.Title, OriginalDestinationIntent: m.OriginalDestinationIntent, Summary: m.Summary, ContextMarkdown: m.ContextMarkdown, ReplyToMessageID: m.ReplyToMessageId, ReplyToMilestoneID: m.ReplyToMilestoneId}
	if c.FormatVersion < 1 || c.FormatVersion > MilestoneReplyFormat {
		return Content{}, invalidField("content.formatVersion")
	}
	if IsCurrentFormat(c.FormatVersion) {
		if c.Summary != "" {
			return Content{}, actionable.New(actionable.MessageHasNoTitle)
		}
		if strings.TrimSpace(c.ContextMarkdown) == "" {
			return Content{}, actionable.New(actionable.MessageBodyRequired)
		}
	}
	for _, f := range []struct {
		name, value string
		max         int
		empty       bool
	}{
		{"content.title", c.Title, 1024, false},
		{"content.originalDestinationIntent", c.OriginalDestinationIntent, 1024, false},
		{"content.summary", c.Summary, 8192, IsCurrentFormat(c.FormatVersion)},
		{"content.contextMarkdown", c.ContextMarkdown, 131072, true},
	} {
		if len(f.value) > f.max || (!f.empty && len(f.value) == 0) || !utf8.ValidString(f.value) || strings.ContainsRune(f.value, 0) {
			return Content{}, invalidField(f.name)
		}
	}
	if !validID(c.ExpectedAuthorUserID) {
		return Content{}, invalidField("content.expectedAuthorUserId")
	}
	if !validID(c.WorkspaceID) {
		return Content{}, invalidField("content.workspaceId")
	}
	for _, f := range []struct {
		name string
		id   *string
	}{{"content.projectId", c.ProjectID}, {"content.existingThreadId", c.ExistingThreadID}, {"content.replyToMessageId", c.ReplyToMessageID}, {"content.replyToMilestoneId", c.ReplyToMilestoneID}} {
		if f.id != nil && !validID(*f.id) {
			return Content{}, invalidField(f.name)
		}
	}
	if m.Destination == nil {
		return Content{}, invalidField("content.destination")
	}
	switch d := m.Destination.Target.(type) {
	case *v1.ContentDestination_LinkedMemberId:
		if d == nil || !validID(d.LinkedMemberId) {
			return Content{}, invalidField("content.destination.linkedMemberId")
		}
		c.Destination = Destination{Kind: "linked", MemberID: d.LinkedMemberId}
	case *v1.ContentDestination_UnlinkedLabel:
		if d == nil || len(d.UnlinkedLabel) == 0 || len(d.UnlinkedLabel) > 1024 || !utf8.ValidString(d.UnlinkedLabel) || strings.ContainsRune(d.UnlinkedLabel, 0) {
			return Content{}, invalidField("content.destination.unlinkedLabel")
		}
		c.Destination = Destination{Kind: "unlinked", Label: d.UnlinkedLabel}
	case *v1.ContentDestination_LinkedMemberSet:
		if d == nil || d.LinkedMemberSet == nil || len(d.LinkedMemberSet.MemberIds) < 2 || len(d.LinkedMemberSet.MemberIds) > MaxRecipients {
			return Content{}, invalidField("content.destination.linkedMemberSet")
		}
		seen := map[string]bool{}
		for _, id := range d.LinkedMemberSet.MemberIds {
			if !validID(id) || seen[id] {
				return Content{}, invalidField("content.destination.linkedMemberSet")
			}
			seen[id] = true
		}
		c.Destination = Destination{Kind: "linkedSet", MemberIDs: append([]string(nil), d.LinkedMemberSet.MemberIds...)}
	case *v1.ContentDestination_TeamId:
		if d == nil || !validID(d.TeamId) {
			return Content{}, invalidField("content.destination.teamId")
		}
		c.Destination = Destination{Kind: "team", TeamID: d.TeamId}
	case *v1.ContentDestination_ReplyAll:
		// Only true, and only as a reply: there must be an existing thread whose participants are addressed.
		if d == nil || !d.ReplyAll || c.ExistingThreadID == nil {
			return Content{}, invalidField("content.destination.replyAll")
		}
		c.Destination = Destination{Kind: "replyAll", ReplyAll: true}
	default:
		return Content{}, invalidField("content.destination")
	}
	for _, text := range []string{c.Title, c.OriginalDestinationIntent, c.Destination.Label, c.Summary, c.ContextMarkdown} {
		if strings.ContainsRune(text, 0) {
			return Content{}, ErrWire
		}
	}
	for _, a := range m.Attachments {
		if a == nil || !validID(a.Id) {
			return Content{}, invalidField("content.attachments.id")
		}
		c.Attachments = append(c.Attachments, Attachment{ID: a.Id, SHA256: a.Sha256, SizeBytes: a.SizeBytes, DetectedMIME: a.DetectedMime, Filename: a.Filename})
	}
	if _, e := Encode(c); e != nil {
		return Content{}, ErrWire
	}
	return c, nil
}
func verifyContent(m *v1.AuthoredContent, expected []byte, owner string) error {
	c, e := FromProto(m)
	if e != nil {
		return e
	}
	if c.ExpectedAuthorUserID != owner || len(expected) != 32 {
		return ErrIntegrity
	}
	d, e := Digest(c)
	if e != nil || !bytes.Equal(d[:], expected) {
		return ErrIntegrity
	}
	return nil
}
func provenance(p *v1.ClientReportedProvenance) bool {
	if p == nil {
		return true
	}
	if !noUnknown(p) {
		return false
	}
	for _, s := range []*string{p.Provider, p.Model, p.Tool, p.Run} {
		if s != nil && (len(*s) == 0 || len(*s) > 256 || !utf8.ValidString(*s) || strings.ContainsRune(*s, 0)) {
			return false
		}
	}
	return true
}

// ValidateSend is pure input/integrity validation, not authorization or CAS.
func ValidateSend(r *v1.SendContentRequest, owner string) error {
	if r == nil || !noUnknown(r) || !validID(r.RequestId) || !provenance(r.ClientReported) {
		return ErrWire
	}
	if e := verifyContent(r.Content, r.ExpectedContentDigest, owner); e != nil {
		return e
	}
	if r.Content.ExistingThreadId == nil {
		if r.ExpectedThreadRevision != nil || (r.Visibility != v1.ThreadVisibility_THREAD_VISIBILITY_UNSPECIFIED &&
			r.Visibility != v1.ThreadVisibility_THREAD_VISIBILITY_PUBLIC && r.Visibility != v1.ThreadVisibility_THREAD_VISIBILITY_PRIVATE) {
			return ErrWire
		}
		return nil
	}
	if r.Visibility != v1.ThreadVisibility_THREAD_VISIBILITY_UNSPECIFIED {
		return ErrWire
	}
	if r.ExpectedThreadRevision == nil || !validRevision(*r.ExpectedThreadRevision) {
		return invalidField("expectedThreadRevision")
	}
	return nil
}

// LinkedDestination reports whether the destination names deliverable recipients (one person, several people
// or an explicit team), as opposed to an unlinked private label.
func LinkedDestination(d *v1.ContentDestination) bool {
	switch d.GetTarget().(type) {
	case *v1.ContentDestination_LinkedMemberId, *v1.ContentDestination_LinkedMemberSet, *v1.ContentDestination_TeamId, *v1.ContentDestination_ReplyAll:
		return true
	}
	return false
}
func ValidateSnapshotRequest(r *v1.GetContentSnapshotRequest) error {
	if r == nil || !noUnknown(r) || !validID(r.WorkspaceId) || !validID(r.ThreadId) || !validID(r.PublishedMessageId) {
		return ErrWire
	}
	return nil
}
