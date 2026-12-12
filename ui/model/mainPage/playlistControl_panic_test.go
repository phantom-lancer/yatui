package mainpage

import (
	"testing"

	"github.com/phantom-lancer/yatui/api"
	"github.com/phantom-lancer/yatui/ui/components/playlist"
	"github.com/phantom-lancer/yatui/ui/components/tracker"
	"github.com/phantom-lancer/yatui/ui/components/tracklist"
)

func TestShufflePlaylistWithNegativeIndicesDoesNotPanic(t *testing.T) {
	tracks := []api.Track{
		{Id: "1", Title: "One", Available: true},
		{Id: "2", Title: "Two", Available: true},
		{Id: "3", Title: "Three", Available: true},
	}

	pl := &playlist.Item{
		Name:          "Test",
		Kind:          playlist.LOCAL,
		Tracks:        tracks,
		CurrentTrack:  -1,
		SelectedTrack: -1,
	}

	likes := map[string]bool{}
	dislikes := map[string]bool{}
	cached := map[string]bool{}

	m := &Model{
		playlists:            playlist.New(nil, "YaMusic"),
		tracklist:            tracklist.New(nil, &likes, &dislikes, &cached),
		tracker:              &tracker.Model{},
		currentPlaylistIndex: 0,
	}
	m.playlists.SetItems([]*playlist.Item{pl})

	stored := m.playlists.SelectedItem()
	m.shufflePlaylist(stored)
	if len(stored.Tracks) != 3 {
		t.Fatalf("expected 3 tracks after shuffle, got %d", len(stored.Tracks))
	}
	if stored.CurrentTrack != -1 {
		t.Fatalf("expected CurrentTrack -1 to remain -1, got %d", stored.CurrentTrack)
	}
	if stored.SelectedTrack != -1 {
		t.Fatalf("expected SelectedTrack -1 to remain -1, got %d", stored.SelectedTrack)
	}
}

func TestRemoveFromPlaylistNegativeIndexDoesNotPanic(t *testing.T) {
	pl := &playlist.Item{
		Name:   "Test",
		Kind:   playlist.LOCAL,
		Tracks: []api.Track{{Id: "1", Title: "One"}},
	}

	m := &Model{}
	if cmd := m.removeFromPlaylist(pl, -1); cmd != nil {
		t.Fatalf("expected nil cmd for negative index, got %v", cmd)
	}
	if cmd := m.removeFromPlaylist(nil, 0); cmd != nil {
		t.Fatalf("expected nil cmd for nil playlist, got %v", cmd)
	}
}
