package store

import "testing"

// The library window saves all settings, with an old copy of what the player
// changed since.
func TestKeepPlayerOwn(t *testing.T) {
	now := SoftwareSettings{DanmakuServer: "http://nas:9321/token", DanmakuOff: true, SpeechLang: "ja", AudioChannels: "5.1"}
	now.Danmaku.Size = 120
	old := SoftwareSettings{Theme: "dark"}
	old.KeepPlayerOwn(now)
	if old.DanmakuServer != now.DanmakuServer || !old.DanmakuOff || old.Danmaku.Size != 120 || old.SpeechLang != "ja" || old.AudioChannels != "5.1" || old.Theme != "dark" {
		t.Errorf("%+v", old)
	}
}
