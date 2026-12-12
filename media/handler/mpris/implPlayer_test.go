//go:build linux && !nomedia

package mpris

import (
	"testing"
	"time"

	"github.com/phantom-lancer/yatui/media/handler"
)

func TestMetadataArtUrl(t *testing.T) {
	mh := &MprisHandler{
		msgChan: make(chan handler.Message),
		ansChan: make(chan any),
	}

	go func() {
		<-mh.msgChan
		mh.ansChan <- handler.TrackMetadata{
			TrackId:  "123",
			Title:    "First",
			Length:   time.Second,
			CoverUrl: "/tmp/yamusic-tui/cover-123.jpg",
		}
		<-mh.msgChan
		mh.ansChan <- handler.TrackMetadata{
			TrackId:  "456",
			Title:    "Second",
			Length:   time.Second,
			CoverUrl: "",
		}
	}()

	md1, err := mh.Metadata()
	if err != nil {
		t.Fatalf("Metadata() 1 error: %v", err)
	}
	if md1.ArtUrl != "file:///tmp/yamusic-tui/cover-123.jpg" {
		t.Fatalf("ArtUrl 1 = %q, want %q", md1.ArtUrl, "file:///tmp/yamusic-tui/cover-123.jpg")
	}

	md2, err := mh.Metadata()
	if err != nil {
		t.Fatalf("Metadata() 2 error: %v", err)
	}
	if md2.ArtUrl != "" {
		t.Fatalf("ArtUrl 2 = %q, want empty string", md2.ArtUrl)
	}
}
