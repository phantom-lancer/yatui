package tracker

import (
	"fmt"
	"io"
	"math"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/phantom-lancer/yatui/api"
	"github.com/phantom-lancer/yatui/config"
	"github.com/phantom-lancer/yatui/equalizer"
	"github.com/phantom-lancer/yatui/log"
	"github.com/phantom-lancer/yatui/stream"
	"github.com/phantom-lancer/yatui/ui/helpers"
	"github.com/phantom-lancer/yatui/ui/model"
	"github.com/phantom-lancer/yatui/ui/style"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/progress"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/ebitengine/oto/v3"
)

type Control uint

const (
	PLAY Control = iota
	PAUSE
	STOP
	NEXT
	PREV
	LIKE
	DISLIKE
	REWIND
	VOLUME
	CACHE_TRACK
	BUFFERING_COMPLETE
	TOGGLE_LYRICS
	TOGGLE_VIEW
	// ENDED is sent when the current track played to its end. It is not the
	// same as NEXT: with "repeat one" the track has to start over instead of
	// switching to the next one.
	ENDED
)

type ProgressControl float64

func (p ProgressControl) Value() float64 {
	return float64(p)
}

// VolumeFadeMsg advances one step of the player's volume fade.
type VolumeFadeMsg struct {
	generation uint64
}

// VolumeFadeStartMsg asks the main page to arm a fade after direct playback
// changes that do not otherwise pass through a tracker control message.
type VolumeFadeStartMsg struct{}

func nextVolumeFadeStep(current, target, increment float64) (float64, bool) {
	if increment == 0 {
		return 0, false
	}
	if current >= target+increment {
		next := current - increment/2
		return next, next != target
	}
	if current <= target-increment {
		next := current + increment/2
		return next, next != target
	}
	if current != target {
		return target, false
	}
	return target, false
}

const (
	_VOLUME_FADE_STEPS     = 2
	_VOLUME_SNAP_THRESHOLD = 0.005 // snap to 0/1 when close enough
	_VOLUME_FADE_PERIOD    = 60 * time.Millisecond
)

type Model struct {
	width                int
	track                api.Track
	lyrics               []api.LyricPair
	lyricsSorted         bool
	progress             progress.Model
	lyricsPreviousStyle  lipgloss.Style
	lyricsNextStyle      lipgloss.Style
	lyricsCurrentStyle   lipgloss.Style
	lyricsContainerStyle lipgloss.Style
	lyricsStylesReady    bool
	volumeBar            progress.Model
	help                 help.Model
	helpMap              *helpKeyMap
	Hidden               bool
	showLyrics           bool
	showError            bool
	errorText            string
	// loading is set while the next track is being downloaded: the title is
	// already shown, but there is nothing to play yet
	loading bool

	paused      bool
	playtime    time.Duration
	playStarted time.Time
	// progressFrac is the real playback position in 0..1. It is drawn with
	// sub-cell precision, so the bar moves smoothly instead of one cell at a
	// time.
	progressFrac         float64
	volume               float64
	volumeIncremet       float64
	volumeFadeGeneration uint64
	lastVolumeKey        time.Time
	rewindAmount         time.Duration
	playerContext  *oto.Context
	player         *oto.Player
	trackWrapper   *readWrapper
	bufferedReader *asyncPCMReader
	outputBufferMs float64

	audioPlayer     atomic.Pointer[oto.Player]
	audioReader     atomic.Pointer[asyncPCMReader]
	audioDurationMs atomic.Int64
	audioSampleRate atomic.Int64
	seekFloorFrac   atomic.Uint64

	program     *tea.Program
	likesMap    *map[string]bool
	dislikesMap *map[string]bool

	// nextTitle is the track that will be played after the current one.
	nextTitle string

	// eqEnabled reports whether the equalizer changes the sound right now.
	eqEnabled bool

	// hover is the control under the mouse pointer; it only changes colors
	// and is updated on mouse motion.
	hover Hover

	// repeatMode controls what happens when the last track ends.
	repeatMode RepeatMode

	regions *Regions
}

// RepeatMode controls what happens when the queue ends.
type RepeatMode int

const (
	RepeatOff RepeatMode = iota // no repeat
	RepeatAll                   // repeat the whole queue
	RepeatOne                   // repeat the current track
)

// Hover names the control the mouse pointer is over.
type Hover int

const (
	HoverNone Hover = iota
	HoverPrev
	HoverPlay
	HoverNext
	HoverRepeat
	HoverProgress
	HoverVolume
	HoverEQ
	HoverLike
	HoverDislike
)

// SetHover marks the control under the pointer. It is cheap: the view is
// re-rendered anyway, so this only flips a small field.
func (m *Model) SetHover(h Hover) {
	m.hover = h
}

func New(p *tea.Program, likesMap *map[string]bool, dislikesMap *map[string]bool) *Model {
	m := &Model{
		program:     p,
		likesMap:    likesMap,
		dislikesMap: dislikesMap,
		progress:    progress.New(),
		volumeBar:   progress.New(),
		help:        help.New(),
		helpMap:     newHelpMap(),
		paused:      true,
		volume:      config.Current.Volume,
		showLyrics:  config.Current.ShowLyrics,
	}

	m.volumeIncremet = m.volume / _VOLUME_FADE_STEPS
	m.rewindAmount = time.Duration(config.Current.RewindDuration) * time.Second

	m.progress.ShowPercentage = false
	m.progress.Empty = m.progress.Full
	m.progress.FullColor = string(style.AccentColor)
	m.progress.EmptyColor = string(style.BackgroundColor)
	// no spring: the bar is rendered straight from the real position with
	// sub-cell precision, so it never lags behind or overshoots
	m.progress.SetSpringOptions(60, 1)

	m.volumeBar.FullColor = string(style.AccentColor)
	m.volumeBar.EmptyColor = string(style.BackgroundColor)
	m.volumeBar.Width = style.VolumeIndicatorWidth
	m.RefreshStyle()

	m.help.Ellipsis = "…"
	m.trackWrapper = &readWrapper{program: m.program}

	bufferMs := config.Current.BufferSize
	if bufferMs < 180 {
		bufferMs = 180
	} else if bufferMs > 500 {
		bufferMs = 500
	}
	m.outputBufferMs = bufferMs
	op := &oto.NewContextOptions{
		SampleRate:   44100,
		ChannelCount: 2,
		BufferSize:   time.Millisecond * time.Duration(bufferMs),
		Format:       oto.FormatSignedInt16LE,
	}

	var err error
	var readyChan chan struct{}
	m.playerContext, readyChan, err = oto.NewContext(op)
	if err != nil {
		log.Print(log.LVL_PANIC, "failed to create player context: %s", err)
		model.PrettyExit(err, 12)
	}
	<-readyChan

	return m
}

// RefreshStyle re-reads the colors from the style package. The progress and
// volume bars keep their colors inside the component, so a theme switch has
// to push them again.
func (m *Model) RefreshStyle() {
	m.progress.FullColor = string(style.AccentColor)
	m.progress.EmptyColor = string(style.BackgroundColor)
	m.volumeBar.FullColor = string(style.AccentColor)
	m.volumeBar.EmptyColor = string(style.BackgroundColor)
	m.lyricsPreviousStyle = lipgloss.NewStyle().Foreground(style.LyricsPreviosTextColor)
	m.lyricsNextStyle = lipgloss.NewStyle().Foreground(style.LyricsNextTextColor)
	m.lyricsCurrentStyle = lipgloss.NewStyle().Foreground(style.LyricsCurrentTextColor)
	m.lyricsContainerStyle = lipgloss.NewStyle().Width(max(0, m.width-4)).AlignHorizontal(lipgloss.Center)
	m.lyricsStylesReady = true
}

// SetNextTrack sets the "next:" line under the current track. An empty title
// hides the line.
func (m *Model) SetNextTrack(title string) {
	m.nextTitle = title
}

// nextTrackLine renders the upcoming track hint, truncated to maxLen cells.
func (m *Model) nextTrackLine(maxLen int) string {
	if m.nextTitle == "" || maxLen <= 0 {
		return ""
	}

	line := style.TrackVersionStyle.Render("Далее: " + m.nextTitle)
	if lipgloss.Width(line) > maxLen {
		line = lipgloss.NewStyle().MaxWidth(maxLen-1).Render(line) + "…"
	}
	return line
}

func (m *Model) Init() tea.Cmd {
	return nil
}

func (m *Model) View() string {
	view, _ := m.view()
	return view
}

// view renders the player and reports clickable areas of the rendered view.
func (m *Model) view() (string, *Regions) {
	if m.Hidden {
		m.regions = nil
		return "", nil
	}

	regions := &Regions{}

	// box borders and padding offsets of the view content
	contentX := style.TrackBoxStyle.GetBorderLeftSize() + style.TrackBoxStyle.GetPaddingLeft()
	contentY := style.TrackBoxStyle.GetBorderTopSize() + style.TrackBoxStyle.GetPaddingTop()

	// transport buttons: prev / play / next, spaced apart so that they
	// stay readable and easy to hit
	var playButton string
	playStyle := style.ActiveButtonStyle.Padding(0, 1).Margin(0)
	if m.hover == HoverPlay {
		playStyle = playStyle.Bold(true).Underline(true)
	}
	if m.IsPlaying() {
		playButton = playStyle.Render(style.IconPlay)
	} else {
		playButton = playStyle.Render(style.IconStop)
	}

	prevStyle := style.ButtonStyle.Padding(0, 1).Margin(0)
	if m.hover == HoverPrev {
		prevStyle = style.ActiveButtonStyle.Padding(0, 1).Margin(0)
	}
	nextStyle := style.ButtonStyle.Padding(0, 1).Margin(0)
	if m.hover == HoverNext {
		nextStyle = style.ActiveButtonStyle.Padding(0, 1).Margin(0)
	}
	prevButton := prevStyle.Render(style.IconPrev)
	nextButton := nextStyle.Render(style.IconNext)

	// repeat button: dim while the repeat is off, accented while it is on,
	// so the three states are told apart at a glance
	repeatStyle := style.ButtonStyle.Padding(0, 1).Margin(0)
	repeatIcon := "🔁"
	switch m.repeatMode {
	case RepeatAll:
		repeatStyle = style.ActiveButtonStyle.Padding(0, 1).Margin(0)
	case RepeatOne:
		repeatStyle = style.ActiveButtonStyle.Padding(0, 1).Margin(0)
		repeatIcon = "🔂"
	}
	if m.hover == HoverRepeat {
		repeatStyle = repeatStyle.Bold(true).Underline(true)
	}
	repeatButton := repeatStyle.Render(repeatIcon)
	repeatButtonWidth := lipgloss.Width(repeatButton)

	transportGap := "  "

	var volumeIndicator string
	var volumeIndicatorWidth int
	var volumeBarX int
	if style.VolumeIndicatorWidth > 0 && m.width > style.VolumeIndicatorAutohide {
		var volumeIcon string
		if m.volume <= 0 {
			volumeIcon = style.IconVolumeOff
		} else if m.volume < 0.1 {
			volumeIcon = style.IconVolumeLow
		} else if m.volume < 0.5 {
			volumeIcon = style.IconVolumeMid
		} else {
			volumeIcon = style.IconVolumeHigh
		}
		volumeFull := style.AccentColor
		if m.hover == HoverVolume || m.hover == HoverProgress {
			volumeFull = style.ActiveTextColor
		}
		m.volumeBar.FullColor = string(volumeFull)
		m.volumeBar.EmptyColor = string(style.BackgroundColor)
		volumeIndicator = " " + volumeIcon + " " + m.volumeBar.ViewAs(m.volume)
		volumeIndicatorWidth = lipgloss.Width(volumeIndicator)
		volumeBarX = 1 + lipgloss.Width(volumeIcon) + 1
	}

	var eqButton string
	var eqButtonWidth int
	if style.VolumeIndicatorWidth > 0 && m.width > style.VolumeIndicatorAutohide {
		eqStyle := style.ButtonStyle.Padding(0, 1).Margin(0)
		if m.hover == HoverEQ {
			eqStyle = style.ActiveButtonStyle.Padding(0, 1).Margin(0)
		}
		eqButton = eqStyle.Render("EQ")
		if m.eqEnabled {
			eqButton = style.ActiveButtonStyle.Padding(0, 1).Margin(0).Render("EQ")
		}
		eqButtonWidth = lipgloss.Width(eqButton)
	}

	// the progress bar must fit between the controls and the volume indicator
	fixedWidth := contentX +
		lipgloss.Width(prevButton) +
		len(transportGap) +
		lipgloss.Width(playButton) +
		len(transportGap) +
		lipgloss.Width(nextButton) +
		len(transportGap) +
		repeatButtonWidth +
		len(transportGap) +
		style.TrackProgressStyle.GetPaddingLeft() +
		volumeIndicatorWidth +
		len(transportGap) +
		eqButtonWidth +
		1
	m.progress.Width = m.width - fixedWidth
	if m.progress.Width < 0 {
		m.progress.Width = 0
	}
	progressFull := style.AccentColor
	if m.hover == HoverProgress || m.hover == HoverVolume {
		progressFull = style.ActiveTextColor
	}
	m.progress.FullColor = string(progressFull)
	m.progress.EmptyColor = string(style.BackgroundColor)
	// the bar is drawn by hand: the bubbles model can only fill whole cells,
	// which makes the bar jump a cell every few seconds on a normal track
	progressBlock := style.TrackProgressStyle.Render(
		renderProgressBar(m.barPercent(), m.progress.Width, progressFull, style.BackgroundColor),
	)
	tracker := lipgloss.JoinHorizontal(
		lipgloss.Top,
		prevButton, transportGap, playButton, transportGap, nextButton, transportGap,
		repeatButton, transportGap,
		progressBlock, volumeIndicator, transportGap, eqButton,
	)

	topOffset := 0
	if m.showLyrics {
		lyrics := m.renderLyrics()
		topOffset += lipgloss.Height(lyrics) + 1
		tracker = lipgloss.JoinVertical(lipgloss.Left, lyrics, "", tracker)
	}

	if m.showError && !config.Current.SuppressErrors {
		errText := "Ошибка: " + m.errorText
		maxLen := m.Width() - 4
		if lipgloss.Width(errText) > maxLen {
			errText = lipgloss.NewStyle().MaxWidth(maxLen-1).Render(errText) + "…"
		}
		topOffset += 2
		tracker = lipgloss.JoinVertical(lipgloss.Left, style.ErrorTextStyle.Render(errText), "", tracker)
	}

	// progress bar row regions
	rowY := contentY + topOffset
	prevW := lipgloss.Width(prevButton)
	playW := lipgloss.Width(playButton)
	nextW := lipgloss.Width(nextButton)
	repeatW := lipgloss.Width(repeatButton)
	gapW := len(transportGap)

	prevX := contentX
	playX := prevX + prevW + gapW
	nextX := playX + playW + gapW
	repeatX := nextX + nextW + gapW
	progressX := repeatX + repeatW + gapW + style.TrackProgressStyle.GetPaddingLeft()
	volumeX := progressX - style.TrackProgressStyle.GetPaddingLeft() + lipgloss.Width(progressBlock)
	eqX := volumeX + volumeBarX + m.volumeBar.Width + gapW

	regions.PrevButton = Rect{X: prevX, Y: rowY, Width: prevW, Height: 1}
	regions.PlayButton = Rect{X: playX, Y: rowY, Width: playW, Height: 1}
	regions.NextButton = Rect{X: nextX, Y: rowY, Width: nextW, Height: 1}
	regions.Repeat = Rect{X: repeatX, Y: rowY, Width: repeatW, Height: 1}
	regions.Progress = Rect{X: progressX, Y: rowY, Width: m.progress.Width, Height: 1}
	regions.Volume = Rect{X: volumeX, Y: rowY, Width: volumeIndicatorWidth, Height: 1}
	regions.VolumeBar = Rect{X: volumeX + volumeBarX, Y: rowY, Width: m.volumeBar.Width, Height: 1}
	regions.EQ = Rect{X: eqX, Y: rowY, Width: eqButtonWidth, Height: 1}
	regions.Dislike = Rect{X: 0, Y: 0, Width: 0, Height: 0}

	titleRowY := rowY + lipgloss.Height(progressBlock)

	var trackTitle string
	disliked := m.dislikesMap != nil && (*m.dislikesMap)[m.track.Id]

	// unavailable and disliked tracks are greyed out
	titleStyle := style.TrackTitleStyle
	artistStyle := style.TrackArtistStyle
	if !m.track.Available || disliked {
		titleStyle = titleStyle.Foreground(style.InactiveTextColor)
		artistStyle = artistStyle.Foreground(style.InactiveTextColor)
	}
	if !m.track.Available || disliked {
		trackTitle = titleStyle.Strikethrough(true).Render(m.track.Title)
	} else {
		trackTitle = titleStyle.Render(m.track.Title)
	}

	versionText := " " + m.track.Version
	if m.loading {
		versionText = " загрузка…"
	}
	trackVersion := style.TrackVersionStyle.Render(versionText)
	trackTitle = lipgloss.JoinHorizontal(lipgloss.Top, trackTitle, trackVersion)

	durTotal := time.Millisecond * time.Duration(m.track.DurationMs)
	durEllapsed := time.Millisecond * time.Duration(float64(m.track.DurationMs)*m.barPercent())
	trackTime := style.TrackVersionStyle.Render(fmt.Sprintf("%02d:%02d/%02d:%02d",
		int(durEllapsed.Minutes()),
		int(durEllapsed.Seconds())%60,
		int(durTotal.Minutes()),
		int(durTotal.Seconds())%60,
	))

	var trackLike string
	if (*m.likesMap)[m.track.Id] {
		trackLike = style.IconLiked + " "
	} else {
		trackLike = style.IconNotLiked + " "
	}

	// the dislike indicator sits next to the like one
	trackDislike := style.TrackAddInfoStyle.Render(style.IconDisliked + " ")

	trackAddInfo := style.TrackAddInfoStyle.Render(trackLike + trackDislike + trackTime)
	addInfoLen := lipgloss.Width(trackAddInfo)
	maxLen := m.Width() - addInfoLen - 4
	stl := lipgloss.NewStyle().MaxWidth(maxLen - 1)

	trackTitleLen := lipgloss.Width(trackTitle)
	if trackTitleLen > maxLen {
		trackTitle = stl.Render(trackTitle) + "…"
	} else if trackTitleLen < maxLen {
		trackTitle += strings.Repeat(" ", maxLen-trackTitleLen)
	}

	trackArtist := artistStyle.Render(helpers.ArtistList(m.track.Artists))
	trackArtistLen := lipgloss.Width(trackArtist)
	if trackArtistLen > maxLen {
		trackArtist = stl.Render(trackArtist) + "…"
	} else if trackArtistLen < maxLen {
		trackArtist += strings.Repeat(" ", maxLen-trackArtistLen)
	}

	trackTitle = lipgloss.NewStyle().Width(m.width - lipgloss.Width(trackAddInfo) - 4).Render(trackTitle)
	trackTitle = lipgloss.JoinHorizontal(lipgloss.Top, trackTitle, trackAddInfo)

	// the "next" line is always reserved, so the player height (and the
	// track list above it) does not jump when the queue ends
	rows := []string{trackTitle, trackArtist, m.nextTrackLine(maxLen), ""}
	trackTitle = lipgloss.JoinVertical(lipgloss.Left, rows...)

	// like / dislike indicator regions on the track title row
	addInfoX := m.width - addInfoLen - 4
	if addInfoX < 0 {
		addInfoX = 0
	}

	regions.Like = Rect{
		X:      contentX + addInfoX,
		Y:      titleRowY,
		Width:  lipgloss.Width(trackLike),
		Height: 1,
	}
	regions.Dislike = Rect{
		X:      contentX + addInfoX + lipgloss.Width(trackLike),
		Y:      titleRowY,
		Width:  lipgloss.Width(trackDislike),
		Height: 1,
	}

	tracker = lipgloss.JoinVertical(lipgloss.Left, tracker, trackTitle)

	m.regions = regions
	return style.TrackBoxStyle.Width(m.width).Render(tracker), regions
}

// Regions returns clickable areas of the last rendered view.
func (m *Model) Regions() *Regions {
	return m.regions
}

func (m *Model) Update(message tea.Msg) (*Model, tea.Cmd) {
	var (
		cmd  tea.Cmd
		cmds []tea.Cmd
	)

	switch msg := message.(type) {
	case tea.KeyMsg:
		controls := config.Current.Controls
		keypress := msg.String()

		switch {
		case controls.PlayerPause.Contains(keypress), controls.PlayerStop.Contains(keypress):
			if m.player == nil {
				break
			}
			if m.IsPlaying() {
				m.Pause()
				cmds = append(cmds, model.Cmd(PAUSE))
			} else {
				m.Play()
				cmds = append(cmds, model.Cmd(PLAY))
			}

		case controls.PlayerRewindForward.Contains(keypress):
			cmds = append(cmds, model.Cmd(NEXT))

		case controls.PlayerRewindBackward.Contains(keypress):
			cmd = m.Rewind(-m.rewindAmount)
			cmds = append(cmds, cmd, model.Cmd(REWIND))

		case controls.PlayerNext.Contains(keypress):
			cmds = append(cmds, model.Cmd(NEXT))

		case controls.PlayerPrevious.Contains(keypress):
			cmds = append(cmds, model.Cmd(PREV))

		case controls.PlayerLike.Contains(keypress):
			cmds = append(cmds, model.Cmd(LIKE))

		case controls.PlayerCache.Contains(keypress):
			if !m.IsStoped() && m.trackWrapper.trackBuffer != nil {
				reader := m.trackWrapper.trackBuffer
				cmds = append(cmds, func() tea.Msg {
					reader.BufferAll()
					return CACHE_TRACK
				})
			}

		case controls.PlayerVolUp.Contains(keypress):
			m.SetVolume(m.volume + m.dynamicVolumeStep())
			cmds = append(cmds, model.Cmd(VOLUME))

		case controls.PlayerVolDown.Contains(keypress):
			m.SetVolume(m.volume - m.dynamicVolumeStep())
			cmds = append(cmds, model.Cmd(VOLUME))

		case controls.PlayerToggleLyrics.Contains(keypress):
			m.SetLirycs(!m.showLyrics)
			cmds = append(cmds, model.Cmd(TOGGLE_LYRICS))
		case controls.PlayerHide.Contains(keypress):
			m.Hidden = !m.Hidden
			cmds = append(cmds, model.Cmd(TOGGLE_VIEW))
		}

	// player control update
	case Control:
		switch msg {
		case PLAY:
			m.Play()
			cmd = m.StartVolumeFade()
			cmds = append(cmds, cmd)
		case PAUSE:
			m.Pause()
		case STOP:
			m.Stop()
		case VOLUME:
			cmd = m.StartVolumeFade()
			cmds = append(cmds, cmd)
		}

	case VolumeFadeMsg:
		if msg.generation == m.volumeFadeGeneration && m.volumeFadeTick() {
			cmd = m.scheduleVolumeFade(msg.generation)
			cmds = append(cmds, cmd)
		}

	// track progress update
	case ProgressControl:
		// the bar is drawn with sub-cell precision from the real position, so
		// it creeps forward instead of jumping a whole cell at a time
		m.progressFrac = clamp01(msg.Value())

	case progress.FrameMsg:
		var progressModel tea.Model
		progressModel, cmd = m.progress.Update(msg)
		m.progress = progressModel.(progress.Model)
		cmds = append(cmds, cmd)
	}

	return m, tea.Batch(cmds...)
}

func (m *Model) SetWidth(width int) {
	if m.width != width {
		m.width = width
		if m.lyricsStylesReady {
			m.lyricsContainerStyle = lipgloss.NewStyle().Width(max(0, width-4)).AlignHorizontal(lipgloss.Center)
		}
	}
	m.help.Width = width - 4
}

func (m *Model) Width() int {
	return m.width
}

func (m *Model) Height() int {
	baseHeight := 4
	if m.showLyrics {
		baseHeight += 4
	}
	if m.showError && !config.Current.SuppressErrors {
		baseHeight += 2
	}
	return baseHeight
}

func (m *Model) Progress() float64 {
	return m.progressFrac
}

// barPercent is the fraction the progress bar and the elapsed time show.
func (m *Model) barPercent() float64 {
	if !m.loading && m.audioReader.Load() != nil && m.audioPlayer.Load() != nil {
		if durationMs := m.audioDurationMs.Load(); durationMs > 0 {
			return clamp01(float64(m.Position()) / float64(time.Duration(durationMs)*time.Millisecond))
		}
	}
	return clamp01(m.progressFrac)
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// audibleDuration estimates the playback position currently reaching the
// speakers by subtracting PCM queued in Oto's player buffer and the average
// 2-period hardware ring-buffer delay (0.75 * outputBufferMs) from the
// position fed into Oto.
func audibleDuration(durationMs int64, fedFrac float64, ready bool, seekFloorFrac float64, bufferedBytes int, sampleRate int, outputBufferMs float64) time.Duration {
	if durationMs <= 0 {
		return 0
	}
	fedFrac = clamp01(fedFrac)
	seekFloorFrac = clamp01(seekFloorFrac)
	if !ready {
		return time.Duration(float64(durationMs) * fedFrac * float64(time.Millisecond))
	}
	if sampleRate <= 0 {
		sampleRate = 44100
	}
	fedMs := float64(durationMs) * fedFrac
	floorMs := float64(durationMs) * seekFloorFrac
	bufferedMs := float64(bufferedBytes) * 1000.0 / float64(sampleRate*4)
	hwDelayMs := outputBufferMs * 0.75
	playedMs := fedMs - bufferedMs - hwDelayMs
	if playedMs < floorMs {
		playedMs = floorMs
	}
	if playedMs < 0 {
		playedMs = 0
	}
	if playedMs > float64(durationMs) {
		playedMs = float64(durationMs)
	}
	return time.Duration(playedMs * float64(time.Millisecond))
}

func playerBufferBytes(outputBufferMs float64, sampleRate int) int {
	if outputBufferMs <= 0 {
		return 0
	}
	if sampleRate <= 0 {
		sampleRate = 44100
	}
	bytes := int(pcmLengthBytes(int(outputBufferMs), sampleRate))
	bytes -= bytes % 4
	if bytes < 4096 {
		bytes = 4096
	}
	return bytes
}

func (m *Model) Position() time.Duration {
	reader := m.audioReader.Load()
	player := m.audioPlayer.Load()
	durationMs := m.audioDurationMs.Load()
	if reader != nil && player != nil && durationMs > 0 {
		return audibleDuration(
			durationMs,
			reader.Progress(),
			reader.IsReady(),
			math.Float64frombits(m.seekFloorFrac.Load()),
			player.BufferedSize(),
			int(m.audioSampleRate.Load()),
			m.outputBufferMs,
		)
	}
	if m.trackWrapper == nil {
		return 0
	}
	return time.Duration(float64(m.track.DurationMs)*m.trackWrapper.Progress()) * time.Millisecond
}

func (m *Model) SetVolume(v float64) {
	if v < _VOLUME_SNAP_THRESHOLD {
		v = 0
	} else if v > 1-_VOLUME_SNAP_THRESHOLD {
		v = 1
	}
	m.volume = v
	m.volumeIncremet = m.volume / _VOLUME_FADE_STEPS
	config.Current.Volume = m.volume
	config.SaveLater()
}

// SetEQ turns the equalizer on or off and sets the gains of its bands.
func (m *Model) SetEQ(enabled bool, gains [equalizer.Bands]float64) {
	if m.trackWrapper == nil {
		return
	}
	m.trackWrapper.SetEQ(enabled, gains)
	m.eqEnabled = enabled
}

// EQEnabled reports whether the equalizer changes the sound right now.
func (m *Model) EQEnabled() bool {
	return m.eqEnabled
}

// EQ reports the current state of the equalizer.
func (m *Model) EQ() (enabled bool, gains [equalizer.Bands]float64) {
	if m.trackWrapper == nil {
		return false, [equalizer.Bands]float64{}
	}
	return m.trackWrapper.EQ()
}

// LastGain reports the correction, in decibels, that the loudness
// normalization applied to the current track. It is 0 when the track is
// played as is or when nothing has been played yet.
func (m *Model) LastGain() float64 {
	if m.trackWrapper == nil {
		return 0
	}
	return math.Float64frombits(atomic.LoadUint64(&m.trackWrapper.gainDB))
}

func (m *Model) SetLirycs(show bool) {
	m.showLyrics = show
	config.Current.ShowLyrics = m.showLyrics
	config.SaveLater()
}

// SetRewind changes the rewind step for the skip keys.
func (m *Model) SetRewind(amount time.Duration) {
	if amount < time.Second {
		amount = time.Second
	}
	m.rewindAmount = amount
	config.Current.RewindDuration = amount.Seconds()
	config.SaveLater()
}

// SetRepeatMode sets the repeat mode for the queue.
func (m *Model) SetRepeatMode(mode RepeatMode) {
	m.repeatMode = mode
}

// RepeatMode returns the current repeat mode.
func (m *Model) RepeatMode() RepeatMode {
	return m.repeatMode
}

// Lyrics reports whether the lyrics panel is shown.
func (m *Model) Lyrics() bool {
	return m.showLyrics
}

func (m *Model) Volume() float64 {
	return m.volume
}

// LoadTrack shows the track that is being downloaded. The player is stopped,
// so the title is the only sign that the new track is on its way.
func (m *Model) LoadTrack(track *api.Track) {
	m.showError = false
	m.track = *track
	m.lyrics = nil
	m.lyricsSorted = true
	m.progressFrac = 0
	m.playtime = 0
	m.loading = true
}

// StartTrack begins the playback of a track. It reports whether the track
// could be played: a broken download leaves the player alone.
func (m *Model) StartTrack(track *api.Track, reader *stream.BufferedStream, lyrics []api.LyricPair) bool {
	m.loading = false
	m.showError = false
	m.volume = config.Current.Volume
	m.volumeIncremet = m.volume / _VOLUME_FADE_STEPS

	if m.player != nil {
		m.Stop()
	}

	m.track = *track
	if err := m.trackWrapper.NewReader(reader, &m.track); err != nil {
		m.ShowError("track download")
		m.paused = true
		return false
	}

	// the equalizer coefficients are computed for the real sample rate of
	// the track
	m.trackWrapper.SetEQRate(m.trackWrapper.SampleRate())
	// The decoder, loudness meter and equalizer run ahead in a bounded worker.
	// Oto only drains ready PCM and never waits for the network or MP3 decoder.
	m.trackWrapper.deferEnded = true
	m.bufferedReader = newAsyncPCMReader(m.trackWrapper)

	m.player = m.playerContext.NewPlayer(m.bufferedReader)
	if bufBytes := playerBufferBytes(m.outputBufferMs, 44100); bufBytes > 0 {
		m.player.SetBufferSize(bufBytes)
	}
	m.seekFloorFrac.Store(math.Float64bits(0))
	m.audioDurationMs.Store(int64(m.track.DurationMs))
	m.audioSampleRate.Store(int64(m.trackWrapper.SampleRate()))
	m.audioReader.Store(m.bufferedReader)
	m.audioPlayer.Store(m.player)
	m.player.SetVolume(0)
	m.player.Play()
	m.lyrics = lyrics
	m.lyricsSorted = lyricsAreSorted(lyrics)
	m.paused = false
	m.playtime = 0
	m.playStarted = time.Now()

	return true
}

func (m *Model) Stop() {
	m.loading = false
	m.volumeFadeGeneration++
	m.audioPlayer.Store(nil)
	m.audioReader.Store(nil)
	m.audioDurationMs.Store(0)
	m.seekFloorFrac.Store(math.Float64bits(0))
	if m.player != nil && m.player.IsPlaying() {
		m.player.SetVolume(0)
		m.player.Pause()
	}

	if m.trackWrapper != nil && m.trackWrapper.trackBuffer != nil {
		if err := m.trackWrapper.trackBuffer.Error(); err != nil {
			m.ShowError("track buffering")
		}
		// Closing the compressed stream wakes the decoder worker if it is
		// waiting for network data. Only then is it safe to join the worker.
		m.trackWrapper.Close()
	}
	if m.bufferedReader != nil {
		_ = m.bufferedReader.Close()
		m.bufferedReader = nil
	}
	if m.player != nil {
		_ = m.player.Close()
		m.player = nil
		m.playtime += time.Since(m.playStarted)
	}
	m.paused = true
}

func (m *Model) IsPlaying() bool {
	// the state is tracked by the model instead of asking the audio player:
	// the player may be busy reading the stream, and the UI must not wait
	// for it
	return m.player != nil && m.trackWrapper != nil && m.trackWrapper.trackBuffer != nil && !m.paused
}

// Paused reports whether the playback is paused.
func (m *Model) Paused() bool {
	return m.paused
}

func (m *Model) IsStoped() bool {
	return m.player == nil || m.trackWrapper == nil || m.trackWrapper.trackBuffer == nil
}

func (m *Model) CurrentTrack() *api.Track {
	return &m.track
}

func (m *Model) Play() {
	if m.player == nil || m.trackWrapper.trackBuffer == nil {
		return
	}
	if !m.paused {
		return
	}
	m.volume = config.Current.Volume
	m.volumeIncremet = m.volume / _VOLUME_FADE_STEPS
	m.player.SetVolume(0)
	m.player.Play()
	m.paused = false
	m.playStarted = time.Now()
}

// Pause stops the playback right away. The volume fade cannot decide whether
// the pause happens: at zero volume there is nothing to fade, and relying on
// the fade stopped the playback only sometimes.
func (m *Model) Pause() {
	m.volumeFadeGeneration++
	if m.player == nil || m.trackWrapper == nil || m.trackWrapper.trackBuffer == nil {
		return
	}
	if m.paused {
		return
	}
	m.playtime += time.Since(m.playStarted)
	m.paused = true
	m.player.SetVolume(0)
	m.player.Pause()
}

func (m *Model) Rewind(amount time.Duration) tea.Cmd {
	if m.player == nil || m.trackWrapper == nil {
		go m.program.Send(STOP)
		return nil
	}

	m.player.SetVolume(0)

	amountMs := float64(amount.Milliseconds())
	length := m.trackWrapper.Length()
	currentPos := int64(float64(length) * m.barPercent())
	byteOffset := int64(math.Round((float64(length) / float64(m.track.DurationMs)) * amountMs))

	// align position by 4 bytes (one stereo frame, 16 bit samples): the
	// alignment must round down, otherwise the channels are shifted
	currentPos += byteOffset
	currentPos -= currentPos % 4

	var targetFrac float64
	if currentPos <= 0 {
		targetFrac = 0
		m.seekFloorFrac.Store(math.Float64bits(targetFrac))
		m.player.Seek(0, io.SeekStart)
	} else if currentPos >= length {
		targetFrac = 1
		m.seekFloorFrac.Store(math.Float64bits(targetFrac))
		m.player.Seek(0, io.SeekEnd)
	} else {
		if length > 0 {
			targetFrac = clamp01(float64(currentPos) / float64(length))
		}
		m.seekFloorFrac.Store(math.Float64bits(targetFrac))
		m.player.Seek(currentPos, io.SeekStart)
	}

	m.progressFrac = targetFrac
	return nil
}

func (m *Model) SetPos(pos time.Duration) {
	if m.player == nil || m.trackWrapper == nil {
		go m.program.Send(STOP)
		return
	}
	if m.track.DurationMs <= 0 {
		return
	}
	length := m.trackWrapper.Length()
	if length <= 0 {
		return
	}

	posMs := pos.Milliseconds()
	if posMs < 0 {
		posMs = 0
	}
	if posMs > int64(m.track.DurationMs) {
		posMs = int64(m.track.DurationMs)
	}
	byteOffset := int64(math.Round((float64(length) / float64(m.track.DurationMs)) * float64(posMs)))

	// align position by 4 bytes (one stereo frame), rounding down
	byteOffset -= byteOffset % 4
	if byteOffset < 0 {
		byteOffset = 0
	}
	if byteOffset > length {
		byteOffset = length - length%4
	}
	targetFrac := clamp01(float64(byteOffset) / float64(length))
	m.seekFloorFrac.Store(math.Float64bits(targetFrac))
	m.player.SetVolume(0)
	if _, err := m.player.Seek(byteOffset, io.SeekStart); err != nil {
		m.trackWrapper.sendSeekError(err)
		return
	}
	m.progressFrac = targetFrac
	m.trackWrapper.setProgress(targetFrac)
}

func (m *Model) TrackBuffer() *stream.BufferedStream {
	return m.trackWrapper.trackBuffer
}

func (m *Model) Playtime() time.Duration {
	if m.paused {
		return m.playtime
	}
	return m.playtime + time.Since(m.playStarted)
}

func (m *Model) ShowError(text string) {
	if human, ok := errorTexts[text]; ok {
		text = human
	}
	m.showError = true
	m.errorText = text
}

func (m *Model) HideError() {
	m.showError = false
}

func (m *Model) dynamicVolumeStep() float64 {
	now := time.Now()
	delta := now.Sub(m.lastVolumeKey)
	m.lastVolumeKey = now

	step := config.Current.VolumeStep
	switch {
	case delta < 80*time.Millisecond:
		return step
	case delta < 200*time.Millisecond:
		return step * 0.4
	default:
		return step * 0.2
	}
}

// StartVolumeFade arms one timer only when the player is running and its
// output volume differs from the configured target.
func (m *Model) StartVolumeFade() tea.Cmd {
	m.volumeFadeGeneration++
	if m.bufferedReader != nil && !m.bufferedReader.IsReady() {
		// The PCM worker sends VolumeFadeStartMsg again once its startup or
		// post-seek queue has reached the priming threshold.
		return nil
	}
	if m.player == nil || m.paused || !m.player.IsPlaying() {
		return nil
	}
	if math.Abs(m.player.Volume()-m.volume) < 0.0001 {
		return nil
	}
	return m.scheduleVolumeFade(m.volumeFadeGeneration)
}

func (m *Model) scheduleVolumeFade(generation uint64) tea.Cmd {
	return tea.Tick(_VOLUME_FADE_PERIOD, func(time.Time) tea.Msg {
		return VolumeFadeMsg{generation: generation}
	})
}

func (m *Model) volumeFadeTick() bool {
	if m.player == nil || m.paused || !m.player.IsPlaying() {
		return false
	}

	next, active := nextVolumeFadeStep(m.player.Volume(), m.volume, m.volumeIncremet)
	m.player.SetVolume(next)
	return active
}

func lyricsAreSorted(lines []api.LyricPair) bool {
	for i := 1; i < len(lines); i++ {
		if lines[i].Timestamp < lines[i-1].Timestamp {
			return false
		}
	}
	return true
}

// findNextLyricIndex returns the first source line after the current timestamp.
// Sorted lyrics use binary search; unsorted input retains the old source-order scan.
func findNextLyricIndex(lines []api.LyricPair, timestamp int, sorted bool) int {
	if sorted {
		return sort.Search(len(lines), func(i int) bool {
			return lines[i].Timestamp > timestamp
		})
	}
	for i := range lines {
		if lines[i].Timestamp > timestamp {
			return i
		}
	}
	return len(lines)
}

func (m *Model) renderLyrics() string {
	currentLine := " "
	nextLine := " "
	previousLine := " "

	if m.player != nil && m.showLyrics {
		switch m.track.LyricsInfo.HasAvailableSyncLyrics {
		case true:
			idx := findNextLyricIndex(m.lyrics, int(m.Position().Milliseconds()), m.lyricsSorted)
			if idx < len(m.lyrics) {
				previousLine = m.tryGetLyricsLine(idx - 2)
				currentLine = m.lyricsBreak(m.tryGetLyricsLine(idx - 1))
				nextLine = m.tryGetLyricsLine(idx)
			}
		case false:
			currentLine = "У этой песни нет синхронизированного текста"
		}
	}

	if !m.lyricsStylesReady {
		m.RefreshStyle()
	}
	previousLine = m.lyricsPreviousStyle.Render(previousLine)
	nextLine = m.lyricsNextStyle.Render(nextLine)
	currentLine = m.lyricsCurrentStyle.Render(currentLine)

	lyrics := lipgloss.JoinVertical(lipgloss.Center, previousLine, currentLine, nextLine)
	lyrics = m.lyricsContainerStyle.Render(lyrics)

	return lyrics
}

func (m *Model) tryGetLyricsLine(idx int) (line string) {
	if idx < 0 || idx >= len(m.lyrics) {
		return
	}
	return m.lyrics[idx].Line
}

func (m *Model) lyricsBreak(line string) (newLine string) {
	if strings.TrimSpace(strings.TrimSpace(line)) != "" {
		return line
	}

	switch m.Position().Milliseconds() % 900 / 300 {
	default:
		newLine = style.IconDotLight + style.IconDotDark + style.IconDotDark
	case 1:
		newLine = style.IconDotDark + style.IconDotLight + style.IconDotDark
	case 2:
		newLine = style.IconDotDark + style.IconDotDark + style.IconDotLight
	}

	return
}
