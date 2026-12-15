package toolmcp

import (
	"encoding/json"
	"testing"
)

func TestCreateBranchArguments(t *testing.T) {
	base := map[string]any{"workspaceId": workspaceID, "threadId": threadID, "title": "Investigate cache", "requestId": id()}
	decode := func(extra map[string]any) (arguments, error) {
		args := map[string]any{}
		for k, v := range base {
			args[k] = v
		}
		for k, v := range extra {
			args[k] = v
		}
		raw, _ := json.Marshal(args)
		return decodeArgs("create-branch", raw)
	}
	a, err := decode(nil)
	if err != nil || a.participants != nil || a.title != "Investigate cache" || a.workspace != workspaceID || a.thread != threadID {
		t.Fatalf("plain branch must seed every parent participant: %+v %v", a, err)
	}
	a, err = decode(map[string]any{"participantIds": []string{recipientID}})
	if err != nil || len(a.participants.GetUserIds()) != 1 {
		t.Fatalf("explicit selection lost: %+v %v", a, err)
	}
	a, err = decode(map[string]any{"participantIds": []string{}})
	if err != nil || a.participants == nil || len(a.participants.UserIds) != 0 {
		t.Fatalf("an empty list must select only the creator: %+v %v", a, err)
	}
	if _, err = decode(map[string]any{"participantIds": nil}); err == nil {
		t.Fatal("null selection must be rejected")
	}
	if _, err = decode(map[string]any{"visibility": "private"}); err == nil {
		t.Fatal("a branch inherits visibility; the option must not exist")
	}
	if readOnlyTool("create-branch") {
		t.Fatal("create-branch changes the workspace")
	}
}
