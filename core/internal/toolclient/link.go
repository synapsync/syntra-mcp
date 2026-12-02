package toolclient

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"

	v1 "syntra.local/mcp/gen/syntra/v1"
)

var (
	ErrLinkOriginUnavailable = errors.New("reconnect through browser login with an HTTPS browser origin to use Syntra links")
	ErrLinkOriginMismatch    = errors.New("Syntra link must use the profile's exact browser origin")
	ErrInvalidLink           = errors.New("expected a Syntra thread or message link with canonical, non-nil UUIDs")
)

const threadLinkPrefix = "/#thread/"

type LinkIDs struct {
	WorkspaceID string
	ThreadID    string
	MessageID   string
}

func ValidateLinkOrigin(profile Profile) error {
	if profile.Version != 2 || ValidateOrigin(profile.BrowserOrigin) != nil {
		return ErrLinkOriginUnavailable
	}
	return nil
}

func ParseLink(profile Profile, raw string) (LinkIDs, error) {
	if err := ValidateLinkOrigin(profile); err != nil {
		return LinkIDs{}, err
	}
	prefix := profile.BrowserOrigin + threadLinkPrefix
	const threadLength = 36 + 1 + 36
	const messageSuffixLength = 3 + 36
	if len(raw) > len(prefix)+threadLength+messageSuffixLength {
		return LinkIDs{}, ErrInvalidLink
	}
	payload, ok := strings.CutPrefix(raw, prefix)
	if !ok {
		return LinkIDs{}, ErrLinkOriginMismatch
	}
	if len(payload) != threadLength && len(payload) != threadLength+messageSuffixLength {
		return LinkIDs{}, ErrInvalidLink
	}
	ids := LinkIDs{WorkspaceID: payload[:36], ThreadID: payload[37:threadLength]}
	if payload[36] != '/' || !validUUID(ids.WorkspaceID) || !validUUID(ids.ThreadID) {
		return LinkIDs{}, ErrInvalidLink
	}
	if len(payload) > threadLength {
		ids.MessageID = payload[threadLength+3:]
		if payload[threadLength:threadLength+3] != "/m/" || !validUUID(ids.MessageID) {
			return LinkIDs{}, ErrInvalidLink
		}
	}
	return ids, nil
}

func BuildLink(profile Profile, workspaceID, threadID, messageID string) (string, error) {
	if err := ValidateLinkOrigin(profile); err != nil {
		return "", err
	}
	if !validUUID(workspaceID) || !validUUID(threadID) || (messageID != "" && !validUUID(messageID)) {
		return "", ErrInvalidLink
	}
	link := profile.BrowserOrigin + threadLinkPrefix + workspaceID + "/" + threadID
	if messageID != "" {
		link += "/m/" + messageID
	}
	return link, nil
}

// AddLinkedMessage annotates only published messages already present in an
// authorized read result. messageID comes from the validated input link.
func AddLinkedMessage(value any, raw []byte, messageID string) ([]byte, error) {
	if messageID == "" {
		return raw, nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	found := false
	switch value.(type) {
	case *v1.Thread:
		// Thread metadata never contains the published message itself.
	case *v1.ListMessagesResponse, *Ancestry:
		_, inherited := value.(*Ancestry)
		var err error
		found, err = markLinkedMessage(fields, messageID, inherited)
		if err != nil {
			return nil, err
		}
	default:
		return raw, nil
	}
	fields["linkedMessageFound"] = json.RawMessage(strconv.FormatBool(found))
	fields["linkedMessageId"] = json.RawMessage(strconv.Quote(messageID))
	return marshalLinkOutput(fields)
}

func markLinkedMessage(fields map[string]json.RawMessage, messageID string, inherited bool) (bool, error) {
	messages, ok := fields["messages"]
	if !ok {
		return false, nil
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(messages, &rows); err != nil {
		return false, err
	}
	target := strconv.Quote(messageID)
	for i, row := range rows {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(row, &entry); err != nil {
			return false, err
		}
		message := entry
		if inherited {
			message = nil
			if err := json.Unmarshal(entry["message"], &message); err != nil {
				return false, err
			}
		}
		if string(message["id"]) != target {
			continue
		}
		message["linked"] = json.RawMessage("true")
		marked, err := marshalLinkOutput(message)
		if err != nil {
			return false, err
		}
		if inherited {
			entry["message"] = marked
			marked, err = marshalLinkOutput(entry)
			if err != nil {
				return false, err
			}
		}
		rows[i] = marked
		fields["messages"], err = marshalLinkOutput(rows)
		return err == nil, err
	}
	return false, nil
}
