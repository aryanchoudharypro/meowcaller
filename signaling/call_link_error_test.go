package signaling

import (
	"errors"
	"testing"

	waBinary "go.mau.fi/whatsmeow/binary"
)

func TestParseCallLinkJoinAckNack(t *testing.T) {
	ack := &waBinary.Node{Tag: "ack", Attrs: waBinary.Attrs{"class": "call", "type": "link_join", "error": "428"}}
	_, err := ParseCallLinkJoinAck(ack)
	var linkErr *CallLinkError
	if !errors.As(err, &linkErr) || linkErr.Code != "428" {
		t.Fatalf("err = %v", err)
	}
}
