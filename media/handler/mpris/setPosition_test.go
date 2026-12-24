//go:build linux && !nomedia

package mpris

import (
	"testing"
	"time"

	"github.com/godbus/dbus/v5"
	"github.com/phantom-lancer/yatui/media/handler"
)

func TestSetPositionAcceptsObjectPathAndRejectsMismatch(t *testing.T) {
	mh := &MprisHandler{
		msgChan: make(chan handler.Message, 2),
		ansChan: make(chan any, 2),
	}

	var trackID string
	var pos int64
	if err := dbus.Store([]any{mprisTrackObjectPath("12345"), int64(30_000_000)}, &trackID, &pos); err != nil {
		t.Fatalf("dbus.Store failed: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		done <- mh.SetPosition(trackID, 30_000_000)
	}()

	req := <-mh.msgChan
	if req.Type != handler.MSG_GET_METADATA {
		t.Fatalf("first message = %v, want MSG_GET_METADATA", req.Type)
	}
	mh.ansChan <- handler.TrackMetadata{TrackId: "12345"}

	setPosMsg := <-mh.msgChan
	if setPosMsg.Type != handler.MSG_SETPOS {
		t.Fatalf("second message = %v, want MSG_SETPOS", setPosMsg.Type)
	}
	if got, ok := setPosMsg.Arg.(time.Duration); !ok || got != 30*time.Second {
		t.Fatalf("MSG_SETPOS arg = %v, want 30s", setPosMsg.Arg)
	}
	if err := <-done; err != nil {
		t.Fatalf("SetPosition returned unexpected error: %v", err)
	}

	// Mismatched trackId must fail.
	go func() {
		done <- mh.SetPosition("/org/mpris/MediaPlayer2/99999", 30_000_000)
	}()
	<-mh.msgChan
	mh.ansChan <- handler.TrackMetadata{TrackId: "12345"}
	if err := <-done; err == nil {
		t.Fatal("expected trackId mismatch error")
	}
}
