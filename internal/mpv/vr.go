package mpv

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/WhiteBr1ck/MyPlayerGO/internal/i18n"
	"github.com/WhiteBr1ck/MyPlayerGO/internal/vfs"
)

// VR panoramic projection for watching 180° / 360° / fisheye / EAC videos on
// a flat monitor via vr-projection.glsl (MAINPRESUB).

const (
	VrDefaultFovDeg        = 100.0
	VrMinFovDeg            = 20.0
	VrMaxFovDeg            = 165.0
	VrDefaultFisheyeFovDeg = 180.0
	VrMinRollDeg           = -45.0
	VrMaxRollDeg           = 45.0
)

// VrMode is the VR projection setup carried in LiveSnapshot.
// Camera angles live separately in VrCamera so high-frequency drags never
// flood the state stream or re-render the player chrome.
type VrMode struct {
	Enabled    bool    `json:"enabled"`
	Geometry   string  `json:"geometry"`           // "flat", "180", "360", "fisheye", "cylindrical", "eac"
	Stereo     string  `json:"stereo"`             // "mono", "sbs", "tb"
	Eye        string  `json:"eye"`                // "left", "right", "both"
	Fov        float64 `json:"fov"`                // horizontal viewing FOV in degrees (20..165)
	Roll       float64 `json:"roll,omitempty"`     // horizon tilt in degrees (-45..45)
	FisheyeFov float64 `json:"fisheyeFov"`         // fisheye lens FOV in degrees (90..360)
	Sampling   string  `json:"sampling"`           // "linear", "mitchell", "lanczos"
	Detected   bool    `json:"detected,omitempty"` // true when the file was recognised as VR
	Source     string  `json:"source,omitempty"`   // "memory", "filename", "shape", "user", ""
}

// VrCamera is the live camera orientation pushed from the player page.
type VrCamera struct {
	Epoch uint64  `json:"epoch"`
	Yaw   float64 `json:"yaw"`   // radians
	Pitch float64 `json:"pitch"` // radians
	Roll  float64 `json:"roll"`  // radians
	Fov   float64 `json:"fov"`   // degrees (<=0 keeps current)
}

// DefaultVrMode is flat 2D playback with sensible defaults ready when VR turns on.
func DefaultVrMode(defaultFov float64) VrMode {
	if defaultFov < VrMinFovDeg || defaultFov > VrMaxFovDeg {
		defaultFov = VrDefaultFovDeg
	}
	return VrMode{
		Enabled:    false,
		Geometry:   "flat",
		Stereo:     "sbs",
		Eye:        "left",
		Fov:        defaultFov,
		FisheyeFov: VrDefaultFisheyeFovDeg,
		Sampling:   "linear",
	}
}

// Normalized clamps fields and resolves unsupported geometry+stereo pairs.
func (m VrMode) Normalized(defaultFov float64) VrMode {
	if defaultFov < VrMinFovDeg || defaultFov > VrMaxFovDeg {
		defaultFov = VrDefaultFovDeg
	}
	if math.IsNaN(m.Fov) || m.Fov <= 0 {
		m.Fov = defaultFov
	} else {
		m.Fov = math.Max(VrMinFovDeg, math.Min(VrMaxFovDeg, m.Fov))
	}
	if math.IsNaN(m.FisheyeFov) || m.FisheyeFov <= 0 {
		m.FisheyeFov = VrDefaultFisheyeFovDeg
	} else {
		m.FisheyeFov = math.Max(90, math.Min(360, m.FisheyeFov))
	}
	if math.IsNaN(m.Roll) || math.IsInf(m.Roll, 0) {
		m.Roll = 0
	} else {
		m.Roll = math.Max(VrMinRollDeg, math.Min(VrMaxRollDeg, m.Roll))
	}
	switch m.Geometry {
	case "180", "360", "fisheye", "cylindrical", "eac":
	default:
		m.Geometry = "flat"
	}
	if !m.Enabled || m.Geometry == "flat" {
		m.Enabled = false
		m.Geometry = "flat"
	}
	switch m.Stereo {
	case "mono", "sbs", "tb":
	default:
		if m.Geometry == "180" || m.Geometry == "fisheye" {
			m.Stereo = "sbs"
		} else {
			m.Stereo = "mono"
		}
	}
	if m.Enabled {
		_, fixedStereo, ok := vrProjectionIndex(m.Geometry, m.Stereo)
		if !ok {
			m.Enabled = false
			m.Geometry = "flat"
		} else {
			m.Stereo = fixedStereo
		}
	}
	switch m.Eye {
	case "left", "right", "both":
	default:
		m.Eye = "left"
	}
	if m.Stereo == "mono" {
		m.Eye = "left"
	}
	switch m.Sampling {
	case "linear", "mitchell", "lanczos":
	default:
		m.Sampling = "linear"
	}
	return m
}

// vrProjectionIndex maps (geometry, stereo) to vr-projection.glsl's vrProj index.
// Unsupported pairings fall back to a supported stereo packing for that geometry.
func vrProjectionIndex(geometry, stereo string) (idx int, resolvedStereo string, ok bool) {
	switch geometry {
	case "360":
		switch stereo {
		case "sbs":
			return 8, "sbs", true
		case "tb":
			return 4, "tb", true
		default:
			return 0, "mono", true
		}
	case "180":
		if stereo == "mono" {
			return 3, "mono", true
		}
		return 2, "sbs", true
	case "fisheye":
		if stereo == "mono" {
			return 9, "mono", true
		}
		return 1, "sbs", true
	case "cylindrical":
		return 5, "mono", true
	case "eac":
		if stereo == "sbs" || stereo == "tb" {
			return 7, "sbs", true
		}
		return 6, "mono", true
	default:
		return 0, stereo, false
	}
}

func vrEyeIndex(eye string) int {
	switch eye {
	case "right":
		return 1
	case "both":
		return 2
	default:
		return 0
	}
}

func vrSampleIndex(s string) int {
	switch s {
	case "mitchell":
		return 1
	case "lanczos":
		return 2
	default:
		return 0
	}
}

func normalizeAngle(a float64) float64 {
	if math.IsNaN(a) || math.IsInf(a, 0) {
		return 0
	}
	return math.Remainder(a, 2*math.Pi)
}

// vrYawLimitRad returns the symmetric horizontal yaw bound (in radians) for
// front-hemisphere formats when 180° clamping is active, or 0 for full 360° wrap.
func vrYawLimitRad(m VrMode, limit180 bool) float64 {
	if !limit180 {
		return 0
	}
	switch m.Geometry {
	case "180":
		return math.Pi / 2
	case "fisheye":
		fov := m.FisheyeFov
		if fov <= 0 {
			fov = VrDefaultFisheyeFovDeg
		}
		if fov < 350 {
			return math.Min(math.Pi, fov*math.Pi/360.0)
		}
	}
	return 0
}

func clampVrCamera(cam VrCamera, m VrMode, fallbackFov float64, limit180 bool) VrCamera {
	const eps = 1e-5
	cam.Yaw = normalizeAngle(cam.Yaw)
	if maxYaw := vrYawLimitRad(m, limit180); maxYaw > 0 {
		cam.Yaw = math.Max(-maxYaw, math.Min(maxYaw, cam.Yaw))
	}
	if math.IsNaN(cam.Pitch) || math.IsInf(cam.Pitch, 0) {
		cam.Pitch = 0
	}
	cam.Pitch = math.Max(-math.Pi/2+eps, math.Min(math.Pi/2-eps, cam.Pitch))
	cam.Roll = math.Max(VrMinRollDeg*math.Pi/180, math.Min(VrMaxRollDeg*math.Pi/180, normalizeAngle(cam.Roll)))
	if math.IsNaN(cam.Fov) || cam.Fov <= 0 {
		cam.Fov = fallbackFov
	}
	cam.Fov = math.Max(VrMinFovDeg, math.Min(VrMaxFovDeg, cam.Fov))
	return cam
}

func vrCamDeltaOpt(m VrMode, cam VrCamera) string {
	fovDeg := m.Fov
	if cam.Fov > 0 {
		fovDeg = cam.Fov
	}
	return fmt.Sprintf(
		"vrFov=%.5f,vrYaw=%.5f,vrPitch=%.5f,vrRoll=%.5f",
		fovDeg*math.Pi/180.0, cam.Yaw, cam.Pitch, cam.Roll,
	)
}

func vrShaderOpts(m VrMode, cam VrCamera) map[string]string {
	proj, _, _ := vrProjectionIndex(m.Geometry, m.Stereo)
	fovDeg := m.Fov
	if cam.Fov > 0 {
		fovDeg = cam.Fov
	}
	return map[string]string{
		"vrFov":     fmt.Sprintf("%.5f", fovDeg*math.Pi/180.0),
		"vrYaw":     fmt.Sprintf("%.5f", cam.Yaw),
		"vrPitch":   fmt.Sprintf("%.5f", cam.Pitch),
		"vrRoll":    fmt.Sprintf("%.5f", cam.Roll),
		"vrProj":    fmt.Sprintf("%d", proj),
		"vrEye":     fmt.Sprintf("%d", vrEyeIndex(m.Eye)),
		"vrFishFov": fmt.Sprintf("%.5f", m.FisheyeFov*math.Pi/180.0),
		"vrSample":  fmt.Sprintf("%d", vrSampleIndex(m.Sampling)),
	}
}

/* ---------- Format detection (DeoVR / HereSphere / SKYBOX conventions) ---------- */

func vrToken(alts string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:` + alts + `)(?:$|[^a-z0-9])`)
}

var (
	reVrEac         = vrToken(`eac360|360eac|eac`)
	reVrFisheyeLens = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(mkx200|mkx22|vrca220|fisheye190|fisheye200|vr200|rf52|f180|180f)(?:$|[^a-z0-9])`)
	reVrFisheyeGen  = vrToken(`dual[._ -]?fisheye|fisheye`)
	reVrCyl         = vrToken(`cylindrical|cylinder`)
	reVr180         = vrToken(`vr180|180x180|180sbs|180_3dh|180_lr|lr_180|half[._ -]?equirect|180`)
	reVr360         = vrToken(`vr360|360x180|360_3dv|360_3dh|360_tb|tb_360|equirectangular|equirect|360`)

	reVrRL     = vrToken(`rl|rlf|right[._ -]?left`)
	reVrBT     = vrToken(`bt|btf|bottom[._ -]?top`)
	reVrSBS    = vrToken(`sbs|hsbs|lr|lrf|3dh|3dsbs|3d-sbs|3d_sbs|side[._ -]?by[._ -]?side|half[._ -]?sbs|half[._ -]?side[._ -]?by[._ -]?side|left[._ -]?right|half[._ -]?lr`)
	reVrTB     = vrToken(`tb|htb|tbf|ou|hou|3dv|over[._ -]?under|top[._ -]?bottom|half[._ -]?ou|half[._ -]?over[._ -]?under|half[._ -]?tb`)
	reVrMono   = vrToken(`2d|mono`)
	reVrBare3D = vrToken(`3d`)

	// Explicit VR markers in titles or folder paths (e.g. [VR], 【VR】, /VR/).
	reVrTag = regexp.MustCompile(`(?i)(?:【vr】|\[vr\]|\(vr\)|(?:^|[^a-z0-9])vr(?:$|[^a-z0-9]))`)
)

func nearRatio(val, target, tol float64) bool {
	return math.Abs(val-target) < tol
}

func fisheyeFovForToken(tok string) float64 {
	switch strings.ToLower(tok) {
	case "vrca220", "mkx22":
		return 220
	case "mkx200", "vr200", "fisheye200":
		return 200
	case "fisheye190", "rf52":
		return 190
	default:
		return 180
	}
}

func matchCustomVrKeyword(text string, keywords []string) bool {
	if len(keywords) == 0 || text == "" {
		return false
	}
	lower := strings.ToLower(text)
	for _, raw := range keywords {
		kw := strings.TrimSpace(raw)
		if kw == "" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(kw), "re:") {
			pat := strings.TrimSpace(kw[3:])
			if pat == "" {
				continue
			}
			if re, err := regexp.Compile("(?i)" + pat); err == nil && re.MatchString(text) {
				return true
			}
			continue
		}
		if strings.Contains(lower, strings.ToLower(kw)) {
			return true
		}
	}
	return false
}

// DetectVrFormat inspects title, path and frame dimensions and returns a VR
// mode when the file is confidently a VR video (Enabled=false for plain 2D).
// Unlike dedicated VR-only players, untagged 2:1 files default to plain 2D so
// 2.00:1 Univisium cinema/series aren't wrapped onto a sphere unless auto2to1
// is explicitly enabled by the user.
func DetectVrFormat(w, h int, title, displayPath, rawPath string, customKeywords []string, auto2to1 bool, defaultFov float64) VrMode {
	base := DefaultVrMode(defaultFov)
	aspect := 0.0
	if w > 0 && h > 0 {
		aspect = float64(w) / float64(h)
	}
	// Combine title and display/raw path so Emby/STRM items whose stream URL
	// omits the filename still match on title or library path.
	text := strings.TrimSpace(title + " " + displayPath + " " + rawPath)

	var geom string
	fisheyeFov := VrDefaultFisheyeFovDeg
	isFisheyeLens := false
	switch {
	case reVrEac.MatchString(text):
		geom = "eac"
	case reVrFisheyeLens.MatchString(text):
		geom = "fisheye"
		isFisheyeLens = true
		if m := reVrFisheyeLens.FindStringSubmatch(text); len(m) > 1 {
			fisheyeFov = fisheyeFovForToken(m[1])
		}
	case reVrFisheyeGen.MatchString(text):
		geom = "fisheye"
	case reVrCyl.MatchString(text):
		geom = "cylindrical"
	case reVr180.MatchString(text):
		geom = "180"
	case reVr360.MatchString(text):
		geom = "360"
	}

	var stereo string
	swapped := false
	switch {
	case reVrRL.MatchString(text):
		stereo, swapped = "sbs", true
	case reVrBT.MatchString(text):
		stereo, swapped = "tb", true
	case reVrSBS.MatchString(text):
		stereo = "sbs"
	case reVrTB.MatchString(text):
		stereo = "tb"
	case reVrMono.MatchString(text):
		stereo = "mono"
	case reVrBare3D.MatchString(text):
		stereo = "sbs"
	}

	makeMode := func(g, s string, sw bool, src string) VrMode {
		eye := "left"
		if s != "mono" && sw {
			eye = "right"
		}
		m := base
		m.Enabled = g != "flat"
		m.Geometry = g
		m.Stereo = s
		m.Eye = eye
		m.FisheyeFov = fisheyeFov
		m.Detected = m.Enabled
		m.Source = src
		return m.Normalized(defaultFov)
	}

	// 1. Both geometry and stereo tags found in filename/title.
	if geom != "" && stereo != "" {
		return makeMode(geom, stereo, swapped, "filename")
	}

	// 2. Geometry tag only: fisheye lenses default to SBS; 180° defaults to SBS
	// when the frame is ~2:1 (two square eyes), otherwise mono; 360° defaults to mono.
	if geom != "" {
		implied := "mono"
		switch {
		case isFisheyeLens:
			implied = "sbs"
		case geom == "180" && nearRatio(aspect, 2.0, 0.05):
			implied = "sbs"
		case geom == "fisheye" && nearRatio(aspect, 2.0, 0.05):
			implied = "sbs"
		case geom == "360" && nearRatio(aspect, 4.0, 0.08):
			implied = "sbs"
		case geom == "360" && (nearRatio(aspect, 1.0, 0.05) || nearRatio(aspect, 0.5, 0.03)):
			implied = "tb"
		}
		return makeMode(geom, implied, false, "filename")
	}

	// 3. Stereo tag only: let the aspect ratio separate VR from flat 3D cinema.
	if stereo != "" && stereo != "mono" {
		if stereo == "sbs" {
			if nearRatio(aspect, 2.0, 0.04) {
				return makeMode("180", "sbs", swapped, "filename")
			}
			if nearRatio(aspect, 4.0, 0.08) {
				return makeMode("360", "sbs", swapped, "filename")
			}
		} else if stereo == "tb" {
			if nearRatio(aspect, 1.0, 0.04) || nearRatio(aspect, 0.5, 0.03) {
				return makeMode("360", "tb", swapped, "filename")
			}
		}
	}
	if stereo == "mono" && nearRatio(aspect, 2.0, 0.03) {
		return makeMode("360", "mono", false, "filename")
	}

	// 4. Generic VR tag ([VR], 【VR】, /VR/) or user custom keywords.
	if reVrTag.MatchString(text) || matchCustomVrKeyword(text, customKeywords) {
		switch {
		case nearRatio(aspect, 4.0, 0.08):
			return makeMode("360", "sbs", swapped, "filename")
		case nearRatio(aspect, 0.5, 0.03):
			return makeMode("360", "tb", swapped, "filename")
		case nearRatio(aspect, 1.0, 0.04) && stereo == "tb":
			return makeMode("360", "tb", swapped, "filename")
		case nearRatio(aspect, 1.0, 0.04):
			return makeMode("180", "mono", false, "filename")
		default:
			if stereo == "tb" {
				return makeMode("360", "tb", swapped, "filename")
			}
			if stereo == "mono" {
				return makeMode("360", "mono", false, "filename")
			}
			return makeMode("180", "sbs", swapped, "filename")
		}
	}

	// 5. Unambiguous VR aspect ratios even with plain filenames.
	if nearRatio(aspect, 4.0, 0.08) {
		return makeMode("360", "sbs", false, "shape")
	}
	if nearRatio(aspect, 0.5, 0.02) {
		return makeMode("360", "tb", false, "shape")
	}

	// 6. Optional high-res 2:1 auto-detect (off by default to protect 2:1 films).
	if auto2to1 && w >= 3840 && nearRatio(aspect, 2.0, 0.05) {
		return makeMode("180", "sbs", false, "shape")
	}

	return base
}

/* ---------- Controller state & methods ---------- */

// vrState holds all per-controller VR projection state; mu serializes VR mode,
// reset and camera IPC (always acquired before Controller.mu).
type vrState struct {
	mu         sync.Mutex
	mode       VrMode
	cam        VrCamera
	camDirty   bool
	camRunning bool
	camFailed  bool
	epoch      uint64
	detected   bool
}

// VrEnabled reports whether VR projection is currently active.
func (c *Controller) VrEnabled() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.vr.mode.Enabled
}

// VrState returns the current VR projection mode.
func (c *Controller) VrState() VrMode {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.vr.mode
}

// VrCamera returns the current live VR camera orientation.
func (c *Controller) VrCamera() VrCamera {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.vr.cam
}

func (c *Controller) vrDefaultFovLocked() float64 {
	if c.store != nil {
		if f := c.store.Snapshot().Settings.VrDefaultFov; f >= VrMinFovDeg && f <= VrMaxFovDeg {
			return f
		}
	}
	return VrDefaultFovDeg
}

func (c *Controller) vrLimit180Locked() bool {
	if c.store != nil {
		return !c.store.Snapshot().Settings.VrLimit180Off
	}
	return true
}

func (c *Controller) vrStopLocked() {
	c.vr.epoch++
	c.vr.camDirty = false
}

func (c *Controller) vrFillSnapshotLocked(s *LiveSnapshot) {
	s.Vr = c.vr.mode
	s.VrEpoch = c.vr.epoch
	if s.Vr.Geometry == "" {
		s.Vr = DefaultVrMode(VrDefaultFovDeg)
	}
}

// vrBeforeLoad disables any active VR projection before replacing the playing
// file so shaders and aspect ratio reset cleanly under vr.mu.
func (c *Controller) vrBeforeLoad() {
	c.vr.mu.Lock()
	defer c.vr.mu.Unlock()
	c.mu.Lock()
	wasVr := c.resetVrForNewFileLocked()
	c.vr.detected = true
	aspect := c.aspectMode
	c.mu.Unlock()
	if wasVr {
		if err := errors.Join(c.syncShaders(), c.SetAspect(aspect)); err != nil {
			c.Notify(i18n.T("mpv.err.vr", err))
		}
	}
}

// vrReadyForSourceLocked arms VR auto-detection once loadInto installs c.source.
func (c *Controller) vrReadyForSourceLocked() {
	c.vr.detected = false
	c.recenterVrLocked(c.vr.cam.Fov)
}

func (c *Controller) applyAspect(keep, override, unscaled string, panscan float64) error {
	return errors.Join(
		c.send("set_property", "keepaspect", keep),
		c.send("set_property", "video-aspect-override", override),
		c.send("set_property", "video-unscaled", unscaled),
		c.send("set_property", "panscan", panscan),
	)
}

// resetVrForNewFileLocked clears per-file VR state when a new file starts.
// Returns true if mpv had VR active and needs shader/aspect cleanup.
func (c *Controller) resetVrForNewFileLocked() bool {
	wasOn := c.vr.mode.Enabled
	fov := c.vrDefaultFovLocked()
	c.vr.mode = DefaultVrMode(fov)
	c.recenterVrLocked(fov)
	c.vr.detected = false
	c.dirty = true
	return wasOn
}

// Invalidate delayed camera updates from either player surface, even if
// the previous and new cameras have exactly the same FOV and roll.
func (c *Controller) recenterVrLocked(fov float64) {
	c.vr.epoch++
	c.vr.cam = VrCamera{Fov: fov, Epoch: c.vr.epoch}
	c.vr.camDirty, c.vr.camFailed = false, false
}

// SetVrMode switches VR projection on/off or updates projection, stereo, eye,
// FOV, fisheye lens FOV or sampling filter.
func (c *Controller) SetVrMode(mode VrMode) error {
	return c.setVrMode(mode, nil)
}

// A detection result may arrive after a file change or a manual selection.
func (c *Controller) setVrMode(mode VrMode, detectedAt *uint64) error {
	c.vr.mu.Lock()
	defer c.vr.mu.Unlock()
	c.mu.Lock()
	if detectedAt != nil && *detectedAt != c.vr.epoch {
		c.mu.Unlock()
		return nil
	}
	c.vr.detected = true
	defaultFov := c.vrDefaultFovLocked()
	wasOn := c.vr.mode.Enabled
	prevGeom, prevStereo := c.vr.mode.Geometry, c.vr.mode.Stereo
	norm := mode.Normalized(defaultFov)
	// Keep the user's current viewing angles when adjusting FOV/roll/eye/sampling;
	// recenter when entering VR or changing the underlying projection layout.
	if !wasOn || !norm.Enabled || norm.Geometry != prevGeom || norm.Stereo != prevStereo {
		norm.Roll = 0
		c.recenterVrLocked(norm.Fov)
	} else {
		c.vr.cam.Fov = norm.Fov
		c.vr.cam.Roll = norm.Roll * math.Pi / 180.0
		c.vr.cam = clampVrCamera(c.vr.cam, norm, norm.Fov, c.vrLimit180Locked())
		norm.Roll = math.Round(c.vr.cam.Roll*180.0/math.Pi*10) / 10
	}
	c.vr.mode = norm
	c.vr.camDirty = false
	cam := c.vr.cam
	aspect := c.aspectMode
	connected := c.cmdc != nil
	hasShader := c.shaderPaths.VrProjection != ""
	c.dirty = true
	c.mu.Unlock()

	if !connected {
		return nil
	}
	var err error
	if norm.Enabled {
		if !hasShader {
			err = errors.New("vr-projection.glsl unavailable")
		} else {
			timeout := 2 * time.Second
			if !wasOn {
				timeout = 8 * time.Second
			}
			if err = c.setShaderOptsTimeout(vrShaderOpts(norm, cam), timeout); err == nil {
				err = c.syncShaders()
			}
		}
		if err == nil && !wasOn {
			err = c.applyAspect("no", "no", "no", 0)
		}
		if err != nil {
			// A partial activation must not leave a stretched 2D picture.
			c.mu.Lock()
			c.vr.mode = DefaultVrMode(defaultFov)
			c.recenterVrLocked(defaultFov)
			c.dirty = true
			c.mu.Unlock()
			err = errors.Join(err, c.syncShaders(), c.SetAspect(aspect))
		}
	} else if wasOn {
		err = errors.Join(c.syncShaders(), c.SetAspect(aspect))
	}
	if err != nil {
		c.Notify(i18n.T("mpv.err.vr", err))
	}
	return err
}

// SetVrCamera records the latest yaw/pitch/roll/fov and wakes the coalescing
// pump so stale intermediate mouse moves never queue up behind an in-flight
// mpv IPC call.
func (c *Controller) SetVrCamera(cam VrCamera) error {
	c.mu.Lock()
	if !c.vr.mode.Enabled || c.cmdc == nil || cam.Epoch != c.vr.epoch {
		c.mu.Unlock()
		return nil
	}
	limit180 := c.vrLimit180Locked()
	fovChanged := cam.Fov > 0 && math.Abs(cam.Fov-c.vr.mode.Fov) >= 0.05
	cam = clampVrCamera(cam, c.vr.mode, c.vr.mode.Fov, limit180)
	rollDeg := math.Round(cam.Roll*180.0/math.Pi*10) / 10
	rollChanged := math.Abs(rollDeg-c.vr.mode.Roll) >= 0.05
	c.vr.cam = cam
	if fovChanged {
		c.vr.mode.Fov = cam.Fov
		c.dirty = true
	}
	if rollChanged {
		c.vr.mode.Roll = rollDeg
		c.dirty = true
	}
	if c.shOpts == nil {
		c.shOpts = map[string]string{}
	}
	fovDeg := c.vr.mode.Fov
	if cam.Fov > 0 {
		fovDeg = cam.Fov
	}
	c.shOpts["vrFov"] = fmt.Sprintf("%.5f", fovDeg*math.Pi/180.0)
	c.shOpts["vrYaw"] = fmt.Sprintf("%.5f", cam.Yaw)
	c.shOpts["vrPitch"] = fmt.Sprintf("%.5f", cam.Pitch)
	c.shOpts["vrRoll"] = fmt.Sprintf("%.5f", cam.Roll)
	c.vr.camDirty = true
	if !c.vr.camRunning {
		c.vr.camRunning = true
		go c.sendVrCamera()
	}
	c.mu.Unlock()
	return nil
}

// Drain only the latest camera. Input never waits for IPC. Taking vr.mu
// before reading the delta orders each write against resets and file changes.
func (c *Controller) sendVrCamera() {
	for {
		c.vr.mu.Lock()
		c.mu.Lock()
		cc := c.cmdc
		if !c.vr.camDirty || !c.vr.mode.Enabled || cc == nil {
			c.vr.camDirty, c.vr.camRunning = false, false
			c.mu.Unlock()
			c.vr.mu.Unlock()
			return
		}
		c.vr.camDirty = false
		delta := vrCamDeltaOpt(c.vr.mode, c.vr.cam)
		c.mu.Unlock()
		_, err := cc.call(400*time.Millisecond, "change-list", "glsl-shader-opts", "add", delta)
		if err != nil {
			// Older mpv builds may only accept the full list.
			err = c.setShaderOpts(nil)
		}
		c.mu.Lock()
		notify := err != nil && !c.vr.camFailed && c.cmdc == cc
		c.vr.camFailed = err != nil
		c.mu.Unlock()
		if notify {
			c.Notify(i18n.T("mpv.err.vr", err))
		}
		c.vr.mu.Unlock()
	}
}

// ResetVrCamera recenters yaw/pitch/roll and resets FOV to the configured default.
func (c *Controller) ResetVrCamera() error {
	c.vr.mu.Lock()
	defer c.vr.mu.Unlock()
	c.mu.Lock()
	if !c.vr.mode.Enabled || c.cmdc == nil {
		c.mu.Unlock()
		return nil
	}
	fov := c.vrDefaultFovLocked()
	c.vr.mode.Fov = fov
	c.vr.mode.Roll = 0
	c.recenterVrLocked(fov)
	m, cam := c.vr.mode, c.vr.cam
	c.dirty = true
	c.mu.Unlock()
	err := c.setShaderOpts(vrShaderOpts(m, cam))
	if err != nil {
		c.Notify(i18n.T("mpv.err.vr", err))
	}
	return err
}

// The event handler captures the epoch before spawning this goroutine.
// source is installed before loadfile; currentReq may still be the last file.
func (c *Controller) maybeDetectVr(w, h int, epoch uint64) error {
	c.mu.Lock()
	req, cb := c.source, c.OnVrDetect
	if epoch != c.vr.epoch || c.vr.detected || cb == nil || w <= 0 || h <= 0 ||
		req.Path == "" || req.BlurayMenu || c.snap.DiscMenuActive || vfs.IsAudioFile(req.Path) || vfs.IsImageFile(req.Path) {
		c.mu.Unlock()
		return nil
	}
	c.vr.detected = true
	c.mu.Unlock()
	if mode := cb(req, w, h); mode != nil {
		return c.setVrMode(*mode, &epoch)
	}
	return nil
}

// ClearVrDetection allows OnVrDetect to run again for the current file.
func (c *Controller) ClearVrDetection() error {
	c.mu.Lock()
	c.vr.detected = false
	w, h, epoch := c.snap.VideoWidth, c.snap.VideoHeight, c.vr.epoch
	c.mu.Unlock()
	return c.maybeDetectVr(w, h, epoch)
}
