package vfs

import "strings"

// 模糊成人海报: the pictures of adult films carry a mark in their address,
// and the pages blur what has it while the setting is on (index.css). Films
// are told by where they come from, never by looking at the picture.

const adultMark = "adult=1"

// AdultRating reports whether an age rating is only given to adult films:
// MetaTube and the tools that write NFOs for numbered films use JP-18+.
// R18+ and NC-17 are given to ordinary films too.
func AdultRating(rating string) bool {
	switch strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(rating), " ", "")) {
	case "JP-18+", "JP-18", "XXX", "US-XXX", "US:XXX", "X18+", "AU-X18+":
		return true
	}
	return false
}

// MarkAdult marks picture addresses ("" stays).
func MarkAdult(urls ...*string) {
	for _, u := range urls {
		switch {
		case *u == "" || IsAdultURL(*u):
		case strings.Contains(*u, "?"):
			*u += "&" + adultMark
		default:
			*u += "?" + adultMark
		}
	}
}

// IsAdultURL reports whether a picture's address has the mark.
func IsAdultURL(u string) bool { return strings.Contains(u, adultMark) }

func (m *MSItem) markAdult() {
	if !AdultRating(m.OfficialRating) {
		return
	}
	MarkAdult(&m.PosterURL, &m.BackdropURL, &m.ThumbURL)
	if m.Media != nil {
		MarkAdult(&m.Media.PosterURL, &m.Media.BackdropURL)
	}
}

func (d *ItemDetail) markAdult() {
	if !AdultRating(d.OfficialRate) {
		return
	}
	MarkAdult(&d.PosterURL, &d.BackdropURL)
	for i := range d.Backdrops {
		MarkAdult(&d.Backdrops[i])
	}
}
