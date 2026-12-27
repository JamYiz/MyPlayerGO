package mpv

import (
	"math"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/store"
)

// Full screen, the subtitles move up while the player's bars would cover them.
// It is one change of sub-pos (no seek; playing, mpv draws it with the film's
// next frame), and only for text in the user's own style: a script (ASS) or
// picture subtitle would run into what its author placed above.

const (
	// textMargin is what mpv leaves under text (sub-margin-y, 34 of 720
	// lines), in percent of the window's height.
	textMargin = 34 / 7.2
	maxSubLift = 30
)

// subLift is how far the main subtitle t (and a second one under it) goes up,
// in percent of the window's height, for bars that reach up to bar (0..1).
// styled: t is our ASS copy of a text file, which mpv keeps inside the picture
// (osd says where that is) and moves by the picture's height.
func subLift(style store.SubtitleStyleSettings, t, second *TrackInfo, styled bool, osd osdDims, bar float64) int {
	if bar <= 0 || t == nil || t.Image || !styled && !isTextCodec(t.Codec) {
		return 0
	}
	if second != nil && second.Image && style.SecondaryPos == "bottom" {
		return 0 // it stays where it is, just above
	}
	reach := bar*100 - textMargin
	if styled {
		reach = bar * 100
		if h := osd.H - max(0, osd.MT) - max(0, osd.MB); osd.H > 0 && h > 1 {
			reach = (bar*osd.H - max(0, osd.MB)) / h * 100
		}
	}
	return int(math.Ceil(max(0, min(maxSubLift, reach-float64(100-style.VerticalPos)))))
}

func (c *Controller) subTrackLocked(id int) *TrackInfo {
	for i, t := range c.snap.Tracks {
		if t.Type == "sub" && t.ID == id && id > 0 {
			return &c.snap.Tracks[i]
		}
	}
	return nil
}

func (c *Controller) subLiftLocked() int {
	t := c.subTrackLocked(c.snap.SubID)
	return subLift(c.subStyle, t, c.subTrackLocked(c.snap.SecondarySubID), t != nil && c.isConvertedLocked(t.ExternalFile), c.osd, c.subBar)
}

// SetSubBar tells how far up from the window's bottom the bars reach (0..1,
// 0: none). seq is the page's clock in ms: a late call doesn't count.
func (c *Controller) SetSubBar(bar, seq float64) {
	c.mu.Lock()
	if seq < c.subBarSeq {
		c.mu.Unlock()
		return
	}
	c.subBarSeq = seq
	c.subBar = bar
	same := c.subLiftLocked() == c.subLifted // most of all: a script or pictures, which stay
	own, line := c.ownText, c.ownLine
	c.mu.Unlock()
	if same {
		return
	}
	c.applySubPos()
	if own {
		c.drawOwnText(line)
	}
}

// resetSubBar: the window enters or leaves full screen.
func (c *Controller) resetSubBar() { c.SetSubBar(0, float64(time.Now().UnixMilli())) }

// applySubPos places both subtitles.
func (c *Controller) applySubPos() {
	c.posMu.Lock()
	defer c.posMu.Unlock()
	c.mu.Lock()
	style, lift := c.subStyle, c.subLiftLocked()
	// 仅对白: picture subtitles (PGS: signs, forced lines placed by the disc)
	// keep their place; the position moves dialogue (text and ASS, whose
	// positioned signs libass leaves alone).
	pos := style.VerticalPos
	if t, ok := c.selectedSub(); ok && t.Image && style.PosDialogueOnly {
		pos = 100
	}
	up := lift > c.subLifted
	c.subLifted = lift
	c.mu.Unlock()
	second := secondarySubPos(style)
	if style.SecondaryPos == "bottom" {
		second = max(0, second-lift)
	}
	// The one ahead goes first: they never lie on each other in between.
	order := [][2]any{{"sub-pos", pos - lift}, {"secondary-sub-pos", second}}
	if up {
		order[0], order[1] = order[1], order[0]
	}
	for _, kv := range order {
		_ = c.send("set_property", kv[0], kv[1])
	}
}
