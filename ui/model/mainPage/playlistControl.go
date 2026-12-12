package mainpage

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/phantom-lancer/yatui/api"
	"github.com/phantom-lancer/yatui/log"
	"github.com/phantom-lancer/yatui/ui/components/input"
	"github.com/phantom-lancer/yatui/ui/components/playlist"
	"github.com/phantom-lancer/yatui/ui/components/search"
	"github.com/phantom-lancer/yatui/ui/components/tracklist"
	"github.com/phantom-lancer/yatui/ui/helpers"
	"github.com/phantom-lancer/yatui/ui/style"
)

func (m *Model) addPlaylistControl(msg search.Control) tea.Cmd {
	var cmd tea.Cmd

	switch msg {
	case search.SELECT:
		m.isAddPlaylistActive = false

		selectedPlaylist := m.playlists.SelectedItem()
		if len(selectedPlaylist.Tracks) == 0 {
			return nil
		}

		playlists := m.playlists.Items()
		inputVal, ok := m.searchDialog.SuggestionValue()
		if !ok {
			return nil
		}

		foundPlaylistIndex := -1
		var foundPlaylist *playlist.Item
		for i := range playlists {
			if playlists[i].Active && playlists[i].Kind >= playlist.USER {
				if strings.EqualFold(playlists[i].Name, inputVal) {
					foundPlaylist = playlists[i]
					foundPlaylistIndex = i
					break
				} else if foundPlaylistIndex < 0 {
					foundPlaylistIndex = i
				}
			}
		}

		if foundPlaylist == nil {
			pl, err := m.client.CreatePlaylist(inputVal, true)
			if err != nil {
				log.Print(log.LVL_ERROR, "failed to create playlist [%s]: %s", inputVal, err)
				m.tracker.ShowError("playlist create")
				return nil
			}

			foundPlaylist = &playlist.Item{
				Name:     pl.Title,
				Kind:     pl.Kind,
				Revision: pl.Revision,
				Active:   true,
				Subitem:  true,
			}

			m.playlists.InsertItem(foundPlaylistIndex, foundPlaylist)
			if foundPlaylistIndex < m.playlists.Index() {
				m.playlists.Select(m.playlists.Index() + 1)
			}
			if m.currentPlaylistIndex >= m.playlists.Index() {
				m.currentPlaylistIndex += 1
			}
		}

		if selectedPlaylist.Kind == foundPlaylist.Kind {
			return nil
		}

		trackIdx := m.playlistTrackIndex(m.tracklist.Index())
		if trackIdx < 0 || trackIdx >= len(selectedPlaylist.Tracks) {
			return nil
		}
		selectedTrack := &selectedPlaylist.Tracks[trackIdx]
		pl, err := m.client.AddToPlaylist(foundPlaylist.Kind, foundPlaylist.Revision, len(foundPlaylist.Tracks), selectedTrack.Id)
		if err != nil {
			log.Print(log.LVL_ERROR, "failed to add track [%s] to playlist [%s]: %s", selectedTrack.Id, foundPlaylist.Name, err)
			m.tracker.ShowError("playlist add")
			return nil
		}

		foundPlaylist.Revision = pl.Revision
		foundPlaylist.Tracks = append(foundPlaylist.Tracks, *selectedTrack)
		cmd = m.playlists.SetItem(foundPlaylistIndex, foundPlaylist)

		if m.currentPlaylistIndex >= 0 && foundPlaylist.IsSame(m.playlists.Items()[m.currentPlaylistIndex]) {
			m.playQueue = foundPlaylist.Tracks
			m.playQueueTrackIndex = foundPlaylist.CurrentTrack
			m.indicateCurrentTrackPlaying(m.tracker.IsPlaying())
		}

		m.showToast("Добавлено в «" + foundPlaylist.Name + "»: " + selectedTrack.Title)
		m.isAddPlaylistActive = false
	case search.CANCEL:
		m.isAddPlaylistActive = false
	case search.UPDATE_SUGGESTIONS:
		inputVal := strings.ToLower(m.searchDialog.InputValue())
		playlists := m.playlists.Items()
		suggestions := make([]string, 0, len(playlists))
		for _, pl := range playlists {
			if !pl.Active || pl.Kind < playlist.USER || (len(inputVal) > 0 && !strings.Contains(strings.ToLower(pl.Name), inputVal)) {
				continue
			}
			suggestions = append(suggestions, pl.Name)
		}
		m.searchDialog.SetSuggestions(suggestions)
	}

	return cmd
}

func (m *Model) renamePlaylistControl(msg input.Control) tea.Cmd {
	var cmd tea.Cmd

	if msg != input.APPLY {
		return nil
	}

	newName := m.inputDialog.Value()
	if len(strings.ReplaceAll(newName, " ", "")) == 0 {
		return nil
	}

	selectedPlaylist := m.playlists.SelectedItem()
	pl, err := m.client.RenamePlaylist(selectedPlaylist.Kind, newName)
	if err != nil {
		log.Print(log.LVL_ERROR, "failed to rename playlist [%s] to '%s': %s", selectedPlaylist.Name, newName, err)
		m.tracker.ShowError("playlist rename")
		return nil
	}

	selectedPlaylist.Name = pl.Title
	selectedPlaylist.Revision = pl.Revision
	m.playlists.SetItem(m.playlists.Index(), selectedPlaylist)

	return cmd
}

func (m *Model) removeFromPlaylist(pl *playlist.Item, index int) tea.Cmd {
	if pl == nil || index < 0 || index >= len(pl.Tracks) {
		return nil
	}

	switch pl.Kind {
	case playlist.NONE, playlist.MYWAVE, playlist.ALBUMS:
		return nil
	case playlist.LIKES:
		selectedTrack := pl.Tracks[index]
		return m.likeTrack(&selectedTrack, pl)
	case playlist.LOCAL:
		selectedTrack := pl.Tracks[index]
		return m.removeCache(&selectedTrack)
	default:
		var cmd tea.Cmd

		if len(pl.Tracks) < 2 {
			err := m.client.RemovePlaylist(pl.Kind)
			if err != nil {
				log.Print(log.LVL_ERROR, "failed to remove playlist [%s]: %s", pl.Name, err)
				m.tracker.ShowError("playlist remove")
				return nil
			}
			if m.currentPlaylistIndex >= m.playlists.Index() {
				m.currentPlaylistIndex -= 1
			}
			m.playlists.RemoveItem(m.playlists.Index())
			if len(m.playlists.Items()) <= m.playlists.Index() {
				m.playlists.Select(0)
			}
			m.displayPlaylist(m.playlists.SelectedItem())
			return nil
		}

		newpl, err := m.client.RemoveFromPlaylist(pl.Kind, pl.Revision, index)
		if err != nil {
			log.Print(log.LVL_ERROR, "failed to remove track [%s] from playlist [%s]: %s", pl.Tracks[index].Id, pl.Name, err)
			m.tracker.ShowError("playlist remove track")
			return nil
		}

		pl.Revision = newpl.Revision
		pl.Tracks = slices.Delete(pl.Tracks, index, index+1)
		if index >= len(pl.Tracks) {
			pl.SelectedTrack = len(pl.Tracks) - 1
		} else {
			pl.SelectedTrack = index
		}
		deleteCurrentTrack := index == pl.CurrentTrack
		if deleteCurrentTrack {
			pl.CurrentTrack = -1
		} else if pl.CurrentTrack > index {
			pl.CurrentTrack--
		}
		cmd = m.playlists.SetItem(m.playlists.Index(), pl)
		m.displayPlaylist(pl)

		if m.currentPlaylistIndex >= 0 && pl.IsSame(m.playlists.Items()[m.currentPlaylistIndex]) {
			m.playQueue = pl.Tracks
			if deleteCurrentTrack {
				m.playQueueTrackIndex -= 1
			} else {
				m.playQueueTrackIndex = pl.CurrentTrack
			}
		}

		return cmd
	}
}

func (m *Model) shufflePlaylist(pl *playlist.Item) tea.Cmd {
	var cmds []tea.Cmd
	if pl == nil || pl.Kind == playlist.MYWAVE || len(pl.Tracks) == 0 {
		return nil
	}

	// the playlist that was clicked is not necessarily the selected one: the
	// shuffled order must be written back to its own place in the sidebar
	index := m.playlistIndex(pl)
	if index < 0 {
		return nil
	}

	currentTrackIndex := pl.CurrentTrack
	selectedTrackIndex := pl.SelectedTrack
	hasCurrent := currentTrackIndex >= 0 && currentTrackIndex < len(pl.Tracks)
	hasSelected := selectedTrackIndex >= 0 && selectedTrackIndex < len(pl.Tracks)
	var currentTrack, selectedTrack api.Track
	if hasCurrent {
		currentTrack = pl.Tracks[currentTrackIndex]
	}
	if hasSelected {
		selectedTrack = pl.Tracks[selectedTrackIndex]
	}

	tracks := make([]api.Track, len(pl.Tracks))
	trackList := make([]tracklist.Item, len(pl.Tracks))
	perm := rand.Perm(len(tracks))

	for i, v := range perm {
		tracks[v] = pl.Tracks[i]
		trackList[v] = tracklist.NewItem(&tracks[v])
		if hasCurrent && currentTrack.Id == tracks[v].Id {
			currentTrackIndex = v
		}
		if hasSelected && selectedTrack.Id == tracks[v].Id {
			selectedTrackIndex = v
		}
	}

	pl.Tracks = tracks
	pl.SelectedTrack = selectedTrackIndex
	pl.CurrentTrack = currentTrackIndex
	cmds = append(cmds, m.playlists.SetItem(index, pl))

	// only the playlist on the screen changes its list
	if m.playlists.Index() == index {
		cmds = append(cmds, m.tracklist.SetItems(trackList))
		m.tracklist.Select(m.tracklistIndex(selectedTrackIndex))
	}
	m.showToast(fmt.Sprintf("Перемешано: %d", len(tracks)))

	if m.currentPlaylistIndex >= 0 && pl.IsSame(m.playlists.Items()[m.currentPlaylistIndex]) {
		m.playQueue = pl.Tracks
		m.playQueueTrackIndex = pl.CurrentTrack
		m.indicateCurrentTrackPlaying(m.tracker.IsPlaying())
	}

	return tea.Batch(cmds...)
}

// playlistIndex returns the place of the playlist in the sidebar, or -1.
func (m *Model) playlistIndex(pl *playlist.Item) int {
	for i, item := range m.playlists.Items() {
		if item == pl {
			return i
		}
	}
	return -1
}

func (m *Model) albumListActive() bool {
	pl := m.playlists.SelectedItem()
	return len(pl.Albums) > 0 && pl.SelectedAlbum < 0
}

func (m *Model) openAlbum(index int) tea.Cmd {
	pl := m.playlists.SelectedItem()
	if index >= len(pl.Albums) {
		return nil
	}

	var albumTracks []api.Track
	for _, volume := range pl.Albums[index].Volumes {
		albumTracks = append(albumTracks, volume...)
	}

	var isCurrentAlbum bool
	if m.currentPlaylistIndex > 0 {
		currentPlaylist := m.playlists.Items()[m.currentPlaylistIndex]
		if currentPlaylist.IsSame(pl) && index == m.currentAlbumIndex {
			isCurrentAlbum = true
		}
	}

	pl.Tracks = albumTracks
	pl.SelectedAlbum = index
	if isCurrentAlbum {
		pl.SelectedTrack = pl.CurrentTrack
	} else {
		pl.SelectedTrack = 0
	}

	m.displayPlaylist(pl)
	m.indicateCurrentTrackPlaying(m.tracker.IsPlaying())
	return m.playlists.SetItem(m.playlists.Index(), pl)
}

func (m *Model) displayPlaylist(pl *playlist.Item) {
	var itemlist []tracklist.Item
	if len(pl.Albums) > 0 && pl.SelectedAlbum < 0 {
		itemlist = make([]tracklist.Item, len(pl.Albums))
		for i := range pl.Albums {
			itemlist[i] = tracklist.NewAlbumItem(&pl.Albums[i])
		}
	} else {
		itemlist = make([]tracklist.Item, 0, len(m.manualQueue)+len(pl.Tracks)+1)

		// the manual track that is playing right now is not a part of the
		// playlist, so it is shown as the first row
		if m.manualPlaying != nil {
			item := tracklist.NewItem(m.manualPlaying)
			item.IsPlaying = m.tracker != nil && m.tracker.IsPlaying()
			itemlist = append(itemlist, item)
		}

		// the tracks the user put in the queue are shown at the top of the
		// list: they are played right after the current track
		for i := range m.manualQueue {
			item := tracklist.NewItem(&m.manualQueue[i])
			item.IsNext = true
			itemlist = append(itemlist, item)
		}

		for i := range pl.Tracks {
			itemlist = append(itemlist, tracklist.NewItem(&pl.Tracks[i]))
		}
		if pl.Rotor && len(itemlist) > 0 {
			itemlist[len(itemlist)-1].IsSuggestion = true
		}
	}

	m.tracklist.SetItems(itemlist)
	m.tracklist.Select(pl.SelectedTrack + m.nextCount())

	switch pl.Kind {
	case playlist.MYWAVE:
		m.tracklist.Title = "Моя волна"
		// the active settings of the wave are shown right next to its name
		if summary := waveSettingsSummary(); summary != "" {
			m.tracklist.Title += " · " + summary
		}
	case playlist.LIKES:
		m.tracklist.Title = "Любимые треки"
	case playlist.LOCAL:
		m.tracklist.Title = "Локальные"
	case playlist.ALBUMS:
		if pl.SelectedAlbum >= 0 {
			album := pl.Albums[pl.SelectedAlbum]
			title := style.TrackTitleStyle.Render(album.Title)
			artists := style.TrackArtistStyle.Render(" (" + helpers.ArtistList(album.Artists) + ")")
			m.tracklist.Title = "Треки из " + title + artists
		} else {
			if pl.Name == "albums" {
				m.tracklist.Title = "Любимые альбомы"
			} else {
				m.tracklist.Title = pl.Name
			}
		}
	default:
		title := style.TrackTitleStyle.Render(pl.Name)
		if pl.Label != "" {
			// the kind of the item is shown, so a playlist, an album and a
			// track list are told apart in the search results
			m.tracklist.Title = "Треки из " + title + style.TrackVersionStyle.Render(" · "+pl.Label)
		} else {
			m.tracklist.Title = "Треки из " + title
		}
	}
}

func (m *Model) indicateCurrentTrackPlaying(playing bool) {
	if m.currentPlaylistIndex < 0 {
		return
	}

	// a track from the queue is playing: the top row of the list is the one
	// that has to be marked, the playlist rows have nothing to do with it
	if m.manualPlaying != nil {
		items := m.tracklist.Items()
		if len(items) > 0 {
			item := items[0]
			item.IsPlaying = playing
			m.tracklist.SetItem(0, item)
		}
		return
	}

	currentPlaylist := m.playlists.Items()[m.currentPlaylistIndex]
	if !currentPlaylist.IsSame(m.playlists.SelectedItem()) || currentPlaylist.CurrentTrack < 0 {
		return
	}

	if len(currentPlaylist.Albums) > 0 && m.currentAlbumIndex != currentPlaylist.SelectedAlbum {
		if currentPlaylist.SelectedAlbum < 0 {
			albums := m.tracklist.Items()
			if m.currentAlbumIndex > -1 && m.currentAlbumIndex < len(albums) {
				// only one album can be marked as the playing one
				for i := range albums {
					if i != m.currentAlbumIndex && albums[i].IsPlaying {
						albums[i].IsPlaying = false
						m.tracklist.SetItem(i, albums[i])
					}
				}

				album := albums[m.currentAlbumIndex]
				album.IsPlaying = playing
				m.tracklist.SetItem(m.currentAlbumIndex, album)
			}
		}
		return
	}

	tracks := m.tracklist.Items()
	index := m.tracklistIndex(currentPlaylist.CurrentTrack)
	if index < 0 || index >= len(tracks) {
		return
	}

	// only one track can be marked as the playing one
	for i := range tracks {
		if i == index || !tracks[i].IsPlaying {
			continue
		}
		tracks[i].IsPlaying = false
		m.tracklist.SetItem(i, tracks[i])
	}

	track := tracks[index]
	track.IsPlaying = playing
	m.tracklist.SetItem(index, track)
}
