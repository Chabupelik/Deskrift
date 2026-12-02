#ifndef DESKRIFT_MEDIA_H
#define DESKRIFT_MEDIA_H

#include <stdint.h>

#ifdef _WIN32
#ifdef DESKRIFT_MEDIA_EXPORTS
#define DESKRIFT_API __declspec(dllexport)
#else
#define DESKRIFT_API __declspec(dllimport)
#endif
#else
#define DESKRIFT_API
#endif

#ifdef __cplusplus
extern "C" {
#endif

typedef struct DeskriftSession DeskriftSession;

typedef struct DeskriftConfig {
    int32_t output_idx;   // Fallback monitor index if coordinate match fails
    int32_t left;         // Monitor virtual-screen left coordinate
    int32_t top;          // Monitor virtual-screen top coordinate
    int32_t width;        // Monitor capture width in pixels
    int32_t height;       // Monitor capture height in pixels
    int32_t scale_width;  // 0 = native resolution, >0 = target scaled width
    int32_t fps;          // Target framerate (used for rate control & pacing)
    int32_t max_bitrate;  // Target max bitrate in bps
    int32_t min_bitrate;  // Target min bitrate in bps
    int32_t gop;          // Keyframe interval in frames
} DeskriftConfig;

typedef struct DeskriftFrameInfo {
    int32_t size;         // Encoded Annex B payload size in bytes
    int32_t is_key;       // 1 if keyframe (IDR), 0 otherwise
    int32_t width;        // Encoded width in pixels (even)
    int32_t height;       // Encoded height in pixels (even)
    char codec[16];       // RFC 6381 codec string e.g. "avc1.42c01f"
    char backend[32];     // Active pipeline e.g. "dxgi+nvenc", "gdi+openh264"
} DeskriftFrameInfo;

// Return codes for deskrift_session_next_frame:
//   > 0 : encoded frame bytes copied into out_buf (equals info->size)
//     0 : idle timeout (no screen change within timeout_ms)
//    -1 : fatal capture/encoder error (err_buf populated; recreate session)
//    -2 : out_buf capacity too small (info->size set to required size; frame queued for retry)

DESKRIFT_API DeskriftSession* deskrift_session_create(
    const DeskriftConfig* cfg,
    char* err_buf,
    int32_t err_buf_cap
);

DESKRIFT_API int32_t deskrift_session_next_frame(
    DeskriftSession* sess,
    uint8_t* out_buf,
    int32_t out_cap,
    int32_t timeout_ms,
    int32_t force_idr,
    DeskriftFrameInfo* info,
    char* err_buf,
    int32_t err_buf_cap
);

DESKRIFT_API void deskrift_session_destroy(DeskriftSession* sess);

#ifdef __cplusplus
}
#endif

#endif // DESKRIFT_MEDIA_H
