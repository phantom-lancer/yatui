package mainpage

import (
	"testing"
	"time"

	"github.com/phantom-lancer/yatui/media/handler"
	"github.com/phantom-lancer/yatui/ui/components/tracker"
)

type recordingMediaHandler struct {
	events []string
	seeks  []time.Duration
}

func (h *recordingMediaHandler) Start(func() error) error         { return nil }
func (h *recordingMediaHandler) Message() <-chan handler.Message  { return nil }
func (h *recordingMediaHandler) SendAnswer(any)                   {}
func (h *recordingMediaHandler) OnEnded()                         { h.events = append(h.events, "ended") }
func (h *recordingMediaHandler) OnVolume()                        { h.events = append(h.events, "volume") }
func (h *recordingMediaHandler) OnPlayback()                      { h.events = append(h.events, "playback") }
func (h *recordingMediaHandler) OnPlayPause()                     { h.events = append(h.events, "playpause") }
func (h *recordingMediaHandler) OnSeek(position time.Duration) {
	h.events = append(h.events, "seek")
	h.seeks = append(h.seeks, position)
}

func TestSyncMprisOnAudioStartSkipsNonPlaying(t *testing.T) {
	mh := &recordingMediaHandler{}
	m := &Model{
		mediaHandler:   mh,
		tracker:        &tracker.Model{},
		mprisNeedSync:  true,
		mprisSyncFloor: 0,
	}

	m.syncMprisOnAudioStart()
	if len(mh.seeks) != 0 {
		t.Fatalf("expected no seek while not playing, got %v", mh.seeks)
	}
	if !m.mprisNeedSync {
		t.Fatal("expected mprisNeedSync to remain true")
	}
}

func TestTrackerPauseAndPlayNotifyMediaHandlerWithSeek(t *testing.T) {
	mh := &recordingMediaHandler{}
	m := &Model{
		mediaHandler: mh,
		tracker:      &tracker.Model{},
	}

	m.Update(tracker.PAUSE)
	if len(mh.events) != 2 || mh.events[0] != "playpause" || mh.events[1] != "seek" {
		t.Fatalf("PAUSE events = %v, want [playpause seek]", mh.events)
	}

	mh.events = nil
	mh.seeks = nil
	m.Update(tracker.PLAY)
	if len(mh.events) != 2 || mh.events[0] != "playpause" || mh.events[1] != "seek" {
		t.Fatalf("PLAY events = %v, want [playpause seek]", mh.events)
	}
}
