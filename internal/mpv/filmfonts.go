package mpv

import (
	"strings"
	"time"
)

// OpenAs, when set, says at which address a film is opened by what reads it
// beside the player (vfs.Gateway.LightAddress).
var OpenAs func(path string) string

func openAs(path string) string {
	if OpenAs == nil {
		return path
	}
	return OpenAs(path)
}

// AddFilmFonts hands the player fonts of the film at path (PlayRequest.Path),
// which it was opened without; false when another one plays by now.
func (c *Controller) AddFilmFonts(path string, files []string) bool {
	c.mu.Lock()
	playing := c.cmdc != nil && c.currentReq.Path == path
	c.mu.Unlock()
	if !playing || len(files) == 0 {
		return playing
	}
	dir := c.fonts.AddFilmFonts(files)
	// mpv reads the folder again only when its name changes.
	if raw, err := c.conn().call(time.Second, "get_property", "sub-fonts-dir"); err == nil && !strings.HasSuffix(rawString(raw), "/") {
		dir += "/"
	}
	return c.send("set_property", "sub-fonts-dir", dir) == nil
}
