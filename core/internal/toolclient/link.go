package toolclient

import (
	"errors"
	"strings"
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
