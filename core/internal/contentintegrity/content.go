// Package contentintegrity defines portable authored-content bytes, not RPC authorization.
package contentintegrity

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	CurrentFormat          = 3 // Current attachment-free format.
	AttachmentFormat       = 4
	MilestoneReplyFormat   = 5  // Reply anchored to a published milestone (with 0..MaxAttachments attachments).
	MaxAttachments         = 10 // Wire maximum for existing v4/v5 snapshots.
	MaxMessageAttachments  = 4
	MaxThreadTitle         = 60
	MaxAttachmentSize        = 10 << 20
	MaxArchiveAttachmentSize = 30 * 1024 * 1024
	MaxVideoAttachmentSize   = 100_000_000
)

func ValidThreadTitle(title string) bool {
	return utf8.ValidString(title) && strings.TrimSpace(title) != "" && utf8.RuneCountInString(title) <= MaxThreadTitle &&
		strings.IndexFunc(title, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }) == -1
}

func IsCurrentFormat(version uint32) bool {
	return version == CurrentFormat || version == AttachmentFormat || version == MilestoneReplyFormat
}

type Attachment struct {
	ID           string `json:"id"`
	SHA256       []byte `json:"sha256"`
	SizeBytes    uint32 `json:"sizeBytes"`
	DetectedMIME string `json:"detectedMime"`
	Filename     string `json:"filename"`
}

func ValidFilename(name string) bool {
	return utf8.ValidString(name) && utf8.RuneCountInString(name) <= 255 &&
		strings.TrimSpace(name) != "" && !strings.ContainsAny(name, "/\\") &&
		strings.IndexFunc(name, func(r rune) bool {
			return unicode.IsControl(r) || r == 0x061c || r == 0x200e || r == 0x200f ||
				r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
		}) == -1
}

// AttachmentSizeLimit is the logical byte limit for a canonical attachment MIME.
func AttachmentSizeLimit(mime string) uint32 {
	switch mime {
	case "video/mp4", "video/quicktime":
		return MaxVideoAttachmentSize
	case "application/zip", "application/gzip", "application/x-tar",
		"application/x-7z-compressed", "application/vnd.rar",
		"application/x-bzip2", "application/x-xz", "application/zstd":
		return MaxArchiveAttachmentSize
	default:
		return MaxAttachmentSize
	}
}

func validMIME(mime string) bool {
	switch mime {
	case "image/png", "image/jpeg", "image/webp", "application/pdf", "text/markdown",
		"text/plain", "application/json", "text/csv", "application/yaml", "text/html",
		"video/mp4", "video/quicktime",
		"application/zip", "application/gzip", "application/x-tar",
		"application/x-7z-compressed", "application/vnd.rar",
		"application/x-bzip2", "application/x-xz", "application/zstd":
		return true
	default:
		return false
	}
}

// MaxRecipients is the structural ceiling of one message's recipient set (also enforced by the database).
// The configured limit may only lower it.
const MaxRecipients = 10

// Destination kinds: "linked" is one person, "linkedSet" two to MaxRecipients distinct people in display
// order, "team" one explicit team expanded to its active members at send time, "replyAll" every other participant
// of the thread expanded at send time, "unlinked" a private label.
type Destination struct {
	Kind      string   `json:"kind"`
	MemberID  string   `json:"memberId,omitempty"`
	MemberIDs []string `json:"memberIds,omitempty"`
	TeamID    string   `json:"teamId,omitempty"`
	Label     string   `json:"label,omitempty"`
	// ReplyAll marks the destination "every other participant of the thread" (existing-thread replies only).
	ReplyAll bool `json:"replyAll,omitempty"`
}
type Content struct {
	Attachments               []Attachment `json:"attachments,omitempty"`
	FormatVersion             uint32       `json:"formatVersion"`
	ExpectedAuthorUserID      string       `json:"expectedAuthorUserId"`
	WorkspaceID               string       `json:"workspaceId"`
	ProjectID                 *string      `json:"projectId"`
	ExistingThreadID          *string      `json:"existingThreadId,omitempty"`
	Title                     string       `json:"title"`
	OriginalDestinationIntent string       `json:"originalDestinationIntent"`
	Destination               Destination  `json:"destination"`
	Summary                   string       `json:"summary"`
	ContextMarkdown           string       `json:"contextMarkdown"`
	ReplyToMessageID          *string      `json:"replyToMessageId,omitempty"`
	ReplyToMilestoneID        *string      `json:"replyToMilestoneId,omitempty"`
}

func Encode(c Content) ([]byte, error) {
	count := len(c.Attachments)
	if (c.FormatVersion == AttachmentFormat && (count == 0 || count > MaxAttachments)) ||
		(c.FormatVersion == MilestoneReplyFormat && count > MaxAttachments) ||
		(c.FormatVersion != AttachmentFormat && c.FormatVersion != MilestoneReplyFormat && count != 0) {
		return nil, errors.New("invalid attachment count for content version")
	}
	if c.FormatVersion != MilestoneReplyFormat && c.ReplyToMilestoneID != nil {
		return nil, errors.New("milestone reply anchor requires format v5")
	}
	switch c.FormatVersion {
	case 1:
		if c.ReplyToMessageID != nil {
			return nil, errors.New("format v1 cannot carry a reply anchor")
		}
	case 2:
		if c.ExistingThreadID == nil || c.ReplyToMessageID == nil {
			return nil, errors.New("format v2 requires an anchored reply")
		}
	case CurrentFormat, AttachmentFormat:
		if c.ReplyToMessageID != nil && c.ExistingThreadID == nil {
			return nil, errors.New("a reply anchor requires an existing thread")
		}
		if c.Summary != "" {
			return nil, errors.New("messages have no title")
		}
		if strings.TrimSpace(c.ContextMarkdown) == "" {
			return nil, errors.New("message body is required")
		}
	case MilestoneReplyFormat:
		if c.ExistingThreadID == nil || c.ReplyToMilestoneID == nil || c.ReplyToMessageID != nil {
			return nil, errors.New("format v5 requires a milestone reply anchor on an existing thread")
		}
		if c.Summary != "" {
			return nil, errors.New("messages have no title")
		}
		if strings.TrimSpace(c.ContextMarkdown) == "" {
			return nil, errors.New("message body is required")
		}
	default:
		return nil, errors.New("unsupported content version")
	}
	out := append([]byte("syntra.authored-content\x00"), byte(c.FormatVersion))
	var failure error
	field := func(s string, max int, allowEmpty bool) {
		if failure != nil {
			return
		}
		if len(s) > max || (!allowEmpty && len(s) == 0) || !utf8.ValidString(s) {
			failure = errors.New("invalid content field")
			return
		}
		out = binary.BigEndian.AppendUint32(out, uint32(len(s)))
		out = append(out, s...)
	}
	optional := func(s *string) {
		if s == nil {
			out = append(out, 0)
		} else {
			out = append(out, 1)
			field(*s, 128, false)
		}
	}
	field(c.ExpectedAuthorUserID, 128, false)
	field(c.WorkspaceID, 128, false)
	optional(c.ProjectID)
	// Slot 5 (formerly area_id) is frozen as the constant ABSENT marker: the v1 byte layout is positional.
	out = append(out, 0)
	optional(c.ExistingThreadID)
	field(c.Title, 1024, false)
	field(c.OriginalDestinationIntent, 1024, false)
	d := c.Destination
	switch d.Kind {
	case "linked":
		if d.Label != "" || len(d.MemberIDs) != 0 || d.TeamID != "" || d.ReplyAll {
			return nil, errors.New("inactive destination variant")
		}
		out = append(out, 1)
		field(d.MemberID, 128, false)
	case "unlinked":
		if d.MemberID != "" || len(d.MemberIDs) != 0 || d.TeamID != "" || d.ReplyAll {
			return nil, errors.New("inactive destination variant")
		}
		out = append(out, 2)
		field(d.Label, 1024, false)
	case "linkedSet":
		if d.MemberID != "" || d.Label != "" || d.TeamID != "" || d.ReplyAll || len(d.MemberIDs) < 2 || len(d.MemberIDs) > MaxRecipients {
			return nil, errors.New("invalid destination")
		}
		seen := map[string]bool{}
		out = append(out, 3)
		out = binary.BigEndian.AppendUint32(out, uint32(len(d.MemberIDs)))
		for _, id := range d.MemberIDs {
			if seen[id] {
				return nil, errors.New("duplicate recipient")
			}
			seen[id] = true
			field(id, 128, false)
		}
	case "team":
		if d.MemberID != "" || d.Label != "" || len(d.MemberIDs) != 0 || d.ReplyAll {
			return nil, errors.New("inactive destination variant")
		}
		out = append(out, 4)
		field(d.TeamID, 128, false)
	case "replyAll":
		if d.MemberID != "" || d.Label != "" || len(d.MemberIDs) != 0 || d.TeamID != "" || !d.ReplyAll || c.ExistingThreadID == nil {
			return nil, errors.New("invalid destination")
		}
		out = append(out, 5)
	default:
		return nil, errors.New("invalid destination")
	}
	if c.FormatVersion < CurrentFormat {
		field(c.Summary, 8192, false)
	}
	field(c.ContextMarkdown, 131072, c.FormatVersion < CurrentFormat)
	if c.FormatVersion >= 2 {
		optional(c.ReplyToMessageID)
	}
	if c.FormatVersion == MilestoneReplyFormat {
		optional(c.ReplyToMilestoneID)
	}
	if c.FormatVersion == AttachmentFormat || c.FormatVersion == MilestoneReplyFormat {
		out = binary.BigEndian.AppendUint32(out, uint32(count))
		seen := make(map[string]bool, count)
		for _, a := range c.Attachments {
			if seen[a.ID] || len(a.SHA256) != sha256.Size || a.SizeBytes == 0 || a.SizeBytes > AttachmentSizeLimit(a.DetectedMIME) ||
				!validMIME(a.DetectedMIME) || !ValidFilename(a.Filename) {
				return nil, errors.New("invalid attachment descriptor")
			}
			seen[a.ID] = true
			field(a.ID, 128, false)
			out = append(out, a.SHA256...)
			out = binary.BigEndian.AppendUint32(out, a.SizeBytes)
			field(a.DetectedMIME, 128, false)
			field(a.Filename, 255*utf8.UTFMax, false)
		}
	}
	if failure != nil {
		return nil, failure
	}
	return out, nil
}
func Digest(c Content) ([32]byte, error) {
	bytes, err := Encode(c)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(bytes), nil
}
