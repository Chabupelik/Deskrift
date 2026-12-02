package encoder

// Frame holds a single H.264 Annex B video frame produced by the encoder.
type Frame struct {
	IsKey   bool
	Codec   string
	Data    []byte
	Width   int
	Height  int
	Backend string
}

// ProfileParams configures capture and encoder settings for a quality preset.
type ProfileParams struct {
	FPS        int
	MaxBitrate int
	MinBitrate int
	GOP        int
	ScaleWidth int // 0 keeps native monitor width
}

var qualityProfiles = map[string]ProfileParams{
	"high": {
		FPS:        60,
		MaxBitrate: 10000000,
		MinBitrate: 2000000,
		GOP:        60,
	},
	"medium": {
		FPS:        30,
		MaxBitrate: 4000000,
		MinBitrate: 1000000,
		GOP:        60,
	},
	"low": {
		FPS:        24,
		MaxBitrate: 2000000,
		MinBitrate: 500000,
		GOP:        48,
		ScaleWidth: 1280,
	},
}

func resolveProfile(quality string) ProfileParams {
	if p, ok := qualityProfiles[quality]; ok {
		return p
	}
	return qualityProfiles["medium"]
}
