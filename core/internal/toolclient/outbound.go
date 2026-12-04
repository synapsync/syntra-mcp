package toolclient

import "errors"

// OutboundApproval applies to operations that can transmit local content,
// publish it, change its destination or retry an earlier transmission.
func OutboundApproval(command string) bool {
	switch command {
	case "prepare", "reply", "link", "publish", "retry", "upload-attachment", "upload_attachment", "close-thread", "edit-message":
		return true
	default:
		return false
	}
}

const OutboundApprovalInstructions = "Show the user the full draft, destination and attachment list in the current conversation before any preparation, upload or publish call. Wait for explicit approval of that exact material. Use reviewed only after that approval, or skip-review only if the user explicitly asks to send without reviewing. Ask again after any change. For retry, retain the same approved request and content."

// ValidateOutboundApproval checks the caller's explicit attestation. The local
// client cannot independently authenticate a human instruction in a host chat.
func ValidateOutboundApproval(value string) error {
	switch value {
	case "reviewed", "skip-review":
		return nil
	default:
		return errors.New("outbound approval requires reviewed or skip-review. " + OutboundApprovalInstructions)
	}
}

const PublishedCorrectionGuidance = "Only the author can edit published text with syntra edit-message (publish capability) or the Syntra web app, while the thread is open and no recipient has read or reviewed the message in Syntra. Share the published message link when available. To add a missing attachment, offer a reply to the original and show the exact draft and attachment for approval before upload."
