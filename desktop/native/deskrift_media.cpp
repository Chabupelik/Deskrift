#define DESKRIFT_MEDIA_EXPORTS
#define WIN32_LEAN_AND_MEAN
#define NOMINMAX

#include "deskrift_media.h"
#include "third_party/nvEncodeAPI.h"

#include <wels/codec_api.h>
#include <wels/codec_app_def.h>
#include <wels/codec_def.h>

#include <windows.h>
#include <d3d11.h>
#include <dxgi1_2.h>

#include <algorithm>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <memory>
#include <string>
#include <vector>

namespace {

constexpr UINT kD3D11AcquireTimeoutMs = 1000;

template <typename T>
void safe_release(T*& ptr) {
    if (ptr) {
        ptr->Release();
        ptr = nullptr;
    }
}

void write_err(char* err_buf, int32_t err_cap, const std::string& msg) {
    if (!err_buf || err_cap <= 0) return;
    std::snprintf(err_buf, static_cast<size_t>(err_cap), "%s", msg.c_str());
}

std::string format_hresult(const char* prefix, HRESULT hr) {
    char buf[192];
    std::snprintf(buf, sizeof(buf), "%s (hr=0x%08lx)", prefix, static_cast<unsigned long>(hr));
    return std::string(buf);
}

int32_t make_even(int32_t v) {
    int32_t even = (v / 2) * 2;
    return even < 16 ? 16 : even;
}

uint64_t qpc_now_us() {
    static LARGE_INTEGER freq = []() {
        LARGE_INTEGER f{};
        QueryPerformanceFrequency(&f);
        return f;
    }();
    LARGE_INTEGER now{};
    QueryPerformanceCounter(&now);
    return static_cast<uint64_t>((now.QuadPart * 1000000LL) / freq.QuadPart);
}

class HighResTimer {
public:
    HighResTimer() {
        HMODULE k32 = GetModuleHandleW(L"kernel32.dll");
        using FnCreateWaitableTimerExW = HANDLE(WINAPI*)(LPSECURITY_ATTRIBUTES, LPCWSTR, DWORD, DWORD);
        if (k32) {
            auto fn = reinterpret_cast<FnCreateWaitableTimerExW>(
                reinterpret_cast<void*>(GetProcAddress(k32, "CreateWaitableTimerExW"))
            );
            if (fn) {
                // CREATE_WAITABLE_TIMER_HIGH_RESOLUTION (Windows 10 1803+) gives ~0.5ms precision.
                timer_ = fn(nullptr, nullptr, 0x00000002, TIMER_ALL_ACCESS);
            }
        }
    }
    ~HighResTimer() {
        if (timer_) CloseHandle(timer_);
    }
    HighResTimer(const HighResTimer&) = delete;
    HighResTimer& operator=(const HighResTimer&) = delete;

    void sleep_us(uint64_t us) const {
        if (us < 500) return;
        if (timer_) {
            LARGE_INTEGER due{};
            uint64_t wait_us = (us > 350) ? (us - 350) : us;
            due.QuadPart = -static_cast<LONGLONG>(wait_us * 10ULL);
            if (SetWaitableTimer(timer_, &due, 0, nullptr, nullptr, FALSE)) {
                WaitForSingleObject(timer_, INFINITE);
                return;
            }
        }
        DWORD ms = static_cast<DWORD>(us / 1000);
        if (ms > 0) Sleep(ms);
    }

private:
    HANDLE timer_ = nullptr;
};

// Extracts "avc1.PPCCLL" from the first SPS NAL (type 7) found in an Annex B buffer.
bool extract_avc1_codec(const uint8_t* data, size_t size, char out_codec[16]) {
    size_t i = 0;
    while (i + 4 < size) {
        size_t sc_len = 0;
        if (i + 3 < size && data[i] == 0x00 && data[i + 1] == 0x00 && data[i + 2] == 0x01) {
            sc_len = 3;
        } else if (data[i] == 0x00 && data[i + 1] == 0x00 && data[i + 2] == 0x00 && data[i + 3] == 0x01) {
            sc_len = 4;
        } else {
            ++i;
            continue;
        }
        size_t nal_start = i + sc_len;
        if (nal_start + 3 < size) {
            uint8_t nal_type = data[nal_start] & 0x1F;
            if (nal_type == 7) {
                std::snprintf(
                    out_codec, 16, "avc1.%02x%02x%02x",
                    data[nal_start + 1], data[nal_start + 2], data[nal_start + 3]
                );
                return true;
            }
        }
        i = nal_start + 1;
    }
    return false;
}

bool contains_idr_nal(const uint8_t* data, size_t size) {
    size_t i = 0;
    while (i + 3 < size) {
        size_t sc_len = 0;
        if (data[i] == 0x00 && data[i + 1] == 0x00 && data[i + 2] == 0x01) {
            sc_len = 3;
        } else if (i + 4 < size && data[i] == 0x00 && data[i + 1] == 0x00 && data[i + 2] == 0x00 && data[i + 3] == 0x01) {
            sc_len = 4;
        } else {
            ++i;
            continue;
        }
        size_t nal_start = i + sc_len;
        if (nal_start < size && (data[nal_start] & 0x1F) == 5) {
            return true;
        }
        i = nal_start + 1;
    }
    return false;
}

// Fast fixed-point BT.601 limited-range BGRA -> I420 converter (1:1 resolution).
void bgra_to_i420_exact(
    const uint8_t* bgra,
    int32_t bgra_stride,
    int32_t width,
    int32_t height,
    uint8_t* dst_y,
    uint8_t* dst_u,
    uint8_t* dst_v
) {
    const int32_t uv_w = width / 2;
    for (int32_t y = 0; y < height; y += 2) {
        const uint8_t* row0 = bgra + static_cast<size_t>(y) * bgra_stride;
        const uint8_t* row1 = bgra + static_cast<size_t>(y + 1) * bgra_stride;
        uint8_t* y0_out = dst_y + static_cast<size_t>(y) * width;
        uint8_t* y1_out = dst_y + static_cast<size_t>(y + 1) * width;
        uint8_t* u_out = dst_u + static_cast<size_t>(y / 2) * uv_w;
        uint8_t* v_out = dst_v + static_cast<size_t>(y / 2) * uv_w;

        for (int32_t x = 0; x < width; x += 2) {
            const uint8_t* p00 = row0 + x * 4;
            const uint8_t* p01 = p00 + 4;
            const uint8_t* p10 = row1 + x * 4;
            const uint8_t* p11 = p10 + 4;

            const int b00 = p00[0], g00 = p00[1], r00 = p00[2];
            const int b01 = p01[0], g01 = p01[1], r01 = p01[2];
            const int b10 = p10[0], g10 = p10[1], r10 = p10[2];
            const int b11 = p11[0], g11 = p11[1], r11 = p11[2];

            y0_out[x]     = static_cast<uint8_t>(((66 * r00 + 129 * g00 + 25 * b00 + 128) >> 8) + 16);
            y0_out[x + 1] = static_cast<uint8_t>(((66 * r01 + 129 * g01 + 25 * b01 + 128) >> 8) + 16);
            y1_out[x]     = static_cast<uint8_t>(((66 * r10 + 129 * g10 + 25 * b10 + 128) >> 8) + 16);
            y1_out[x + 1] = static_cast<uint8_t>(((66 * r11 + 129 * g11 + 25 * b11 + 128) >> 8) + 16);

            const int r_avg = (r00 + r01 + r10 + r11 + 2) >> 2;
            const int g_avg = (g00 + g01 + g10 + g11 + 2) >> 2;
            const int b_avg = (b00 + b01 + b10 + b11 + 2) >> 2;

            u_out[x >> 1] = static_cast<uint8_t>(((-38 * r_avg - 74 * g_avg + 112 * b_avg + 128) >> 8) + 128);
            v_out[x >> 1] = static_cast<uint8_t>(((112 * r_avg - 94 * g_avg - 18 * b_avg + 128) >> 8) + 128);
        }
    }
}

// Fast 16.16 fixed-point bilinear downscale + BT.601 BGRA -> I420 converter.
void bgra_scale_to_i420(
    const uint8_t* bgra,
    int32_t bgra_stride,
    int32_t src_w,
    int32_t src_h,
    int32_t dst_w,
    int32_t dst_h,
    uint8_t* dst_y,
    uint8_t* dst_u,
    uint8_t* dst_v,
    std::vector<int32_t>& x_idx,
    std::vector<int32_t>& x_frac
) {
    if (static_cast<int32_t>(x_idx.size()) != dst_w) {
        x_idx.resize(dst_w);
        x_frac.resize(dst_w);
        const int64_t step_x = (static_cast<int64_t>(src_w - 1) << 16) / std::max(dst_w - 1, 1);
        for (int32_t x = 0; x < dst_w; ++x) {
            int64_t fx = x * step_x;
            int32_t ix = static_cast<int32_t>(fx >> 16);
            if (ix >= src_w - 1) {
                ix = src_w - 2;
                fx = static_cast<int64_t>(src_w - 1) << 16;
            }
            if (ix < 0) ix = 0;
            x_idx[x] = ix;
            x_frac[x] = static_cast<int32_t>((fx - (static_cast<int64_t>(ix) << 16)) >> 8);
        }
    }

    auto sample_bgra = [&](const uint8_t* r0, const uint8_t* r1, int32_t wy, int32_t x, int& r, int& g, int& b) {
        const int32_t ix = x_idx[x];
        const int32_t wx = x_frac[x];
        const int32_t iwx = 256 - wx;
        const int32_t iwy = 256 - wy;

        const uint8_t* p00 = r0 + ix * 4;
        const uint8_t* p01 = p00 + 4;
        const uint8_t* p10 = r1 + ix * 4;
        const uint8_t* p11 = p10 + 4;

        const int b0 = (p00[0] * iwx + p01[0] * wx) >> 8;
        const int g0 = (p00[1] * iwx + p01[1] * wx) >> 8;
        const int r0v = (p00[2] * iwx + p01[2] * wx) >> 8;
        const int b1 = (p10[0] * iwx + p11[0] * wx) >> 8;
        const int g1 = (p10[1] * iwx + p11[1] * wx) >> 8;
        const int r1v = (p10[2] * iwx + p11[2] * wx) >> 8;

        b = (b0 * iwy + b1 * wy) >> 8;
        g = (g0 * iwy + g1 * wy) >> 8;
        r = (r0v * iwy + r1v * wy) >> 8;
    };

    const int64_t step_y = (static_cast<int64_t>(src_h - 1) << 16) / std::max(dst_h - 1, 1);
    const int32_t uv_w = dst_w / 2;

    for (int32_t y = 0; y < dst_h; y += 2) {
        auto row_params = [&](int32_t yy, const uint8_t*& ra, const uint8_t*& rb, int32_t& wy) {
            int64_t fy = yy * step_y;
            int32_t iy = static_cast<int32_t>(fy >> 16);
            if (iy >= src_h - 1) {
                iy = src_h - 2;
                fy = static_cast<int64_t>(src_h - 1) << 16;
            }
            if (iy < 0) iy = 0;
            ra = bgra + static_cast<size_t>(iy) * bgra_stride;
            rb = ra + bgra_stride;
            wy = static_cast<int32_t>((fy - (static_cast<int64_t>(iy) << 16)) >> 8);
        };

        const uint8_t *r0a = nullptr, *r0b = nullptr;
        const uint8_t *r1a = nullptr, *r1b = nullptr;
        int32_t wy0 = 0, wy1 = 0;
        row_params(y, r0a, r0b, wy0);
        row_params(y + 1, r1a, r1b, wy1);

        uint8_t* y0_out = dst_y + static_cast<size_t>(y) * dst_w;
        uint8_t* y1_out = dst_y + static_cast<size_t>(y + 1) * dst_w;
        uint8_t* u_out = dst_u + static_cast<size_t>(y / 2) * uv_w;
        uint8_t* v_out = dst_v + static_cast<size_t>(y / 2) * uv_w;

        for (int32_t x = 0; x < dst_w; x += 2) {
            int r00, g00, b00, r01, g01, b01;
            int r10, g10, b10, r11, g11, b11;
            sample_bgra(r0a, r0b, wy0, x,     r00, g00, b00);
            sample_bgra(r0a, r0b, wy0, x + 1, r01, g01, b01);
            sample_bgra(r1a, r1b, wy1, x,     r10, g10, b10);
            sample_bgra(r1a, r1b, wy1, x + 1, r11, g11, b11);

            y0_out[x]     = static_cast<uint8_t>(((66 * r00 + 129 * g00 + 25 * b00 + 128) >> 8) + 16);
            y0_out[x + 1] = static_cast<uint8_t>(((66 * r01 + 129 * g01 + 25 * b01 + 128) >> 8) + 16);
            y1_out[x]     = static_cast<uint8_t>(((66 * r10 + 129 * g10 + 25 * b10 + 128) >> 8) + 16);
            y1_out[x + 1] = static_cast<uint8_t>(((66 * r11 + 129 * g11 + 25 * b11 + 128) >> 8) + 16);

            const int r_avg = (r00 + r01 + r10 + r11 + 2) >> 2;
            const int g_avg = (g00 + g01 + g10 + g11 + 2) >> 2;
            const int b_avg = (b00 + b01 + b10 + b11 + 2) >> 2;

            u_out[x >> 1] = static_cast<uint8_t>(((-38 * r_avg - 74 * g_avg + 112 * b_avg + 128) >> 8) + 128);
            v_out[x >> 1] = static_cast<uint8_t>(((112 * r_avg - 94 * g_avg - 18 * b_avg + 128) >> 8) + 128);
        }
    }
}

// ---------------------------------------------------------------------------
// OpenH264 Software Encoder (static BSD-2-Clause libopenh264.a)
// ---------------------------------------------------------------------------
class OpenH264Encoder {
public:
    ~OpenH264Encoder() { destroy(); }

    bool init(int32_t enc_w, int32_t enc_h, int32_t fps, int32_t max_bitrate, int32_t gop, std::string& err) {
        destroy();
        if (WelsCreateSVCEncoder(&enc_) != 0 || !enc_) {
            err = "WelsCreateSVCEncoder failed";
            return false;
        }

        int log_level = WELS_LOG_QUIET;
        enc_->SetOption(ENCODER_OPTION_TRACE_LEVEL, &log_level);

        SEncParamExt param{};
        enc_->GetDefaultParams(&param);

        SYSTEM_INFO si{};
        GetSystemInfo(&si);
        int threads = std::clamp(static_cast<int>(si.dwNumberOfProcessors), 1, 4);
        threads = std::min(threads, std::max(enc_h / 16, 1));

        param.iUsageType = SCREEN_CONTENT_REAL_TIME;
        param.fMaxFrameRate = static_cast<float>(std::max(fps, 1));
        param.iPicWidth = enc_w;
        param.iPicHeight = enc_h;
        param.iTargetBitrate = std::max(max_bitrate, 500000);
        param.iMaxBitrate = std::max(max_bitrate * 3 / 2, 1000000);
        param.iRCMode = RC_BITRATE_MODE;
        param.iMaxQp = 34;
        param.iMinQp = 14;
        param.iTemporalLayerNum = 1;
        param.iSpatialLayerNum = 1;
        param.bEnableDenoise = false;
        param.bEnableBackgroundDetection = false;
        param.bEnableAdaptiveQuant = false;
        param.bEnableFrameSkip = false; // Idle frames are skipped upstream before EncodeFrame
        param.bEnableLongTermReference = false;
        param.bEnableSceneChangeDetect = true;
        param.bPrefixNalAddingCtrl = false;
        param.iComplexityMode = LOW_COMPLEXITY;
        param.uiIntraPeriod = static_cast<unsigned int>(std::max(gop * 2, 120));
        param.eSpsPpsIdStrategy = CONSTANT_ID;
        param.iLoopFilterDisableIdc = 0;
        param.iMultipleThreadIdc = static_cast<unsigned short>(threads);

        param.sSpatialLayers[0].iVideoWidth = enc_w;
        param.sSpatialLayers[0].iVideoHeight = enc_h;
        param.sSpatialLayers[0].fFrameRate = param.fMaxFrameRate;
        param.sSpatialLayers[0].iSpatialBitrate = param.iTargetBitrate;
        param.sSpatialLayers[0].iMaxSpatialBitrate = param.iMaxBitrate;
        param.sSpatialLayers[0].uiProfileIdc = PRO_BASELINE;
        param.sSpatialLayers[0].uiLevelIdc = LEVEL_UNKNOWN;
        param.sSpatialLayers[0].sSliceArgument.uiSliceMode = SM_FIXEDSLCNUM_SLICE;
        param.sSpatialLayers[0].sSliceArgument.uiSliceNum = static_cast<unsigned int>(threads);

        if (enc_->InitializeExt(&param) != 0) {
            err = "OpenH264 InitializeExt failed";
            destroy();
            return false;
        }

        int fmt = videoFormatI420;
        enc_->SetOption(ENCODER_OPTION_DATAFORMAT, &fmt);

        enc_w_ = enc_w;
        enc_h_ = enc_h;
        const size_t y_size = static_cast<size_t>(enc_w) * enc_h;
        const size_t uv_size = y_size / 4;
        y_plane_.resize(y_size);
        u_plane_.resize(uv_size);
        v_plane_.resize(uv_size);
        return true;
    }

    bool encode_bgra(
        const uint8_t* bgra,
        int32_t bgra_stride,
        int32_t src_w,
        int32_t src_h,
        bool force_idr,
        int64_t pts_ms,
        std::vector<uint8_t>& out,
        bool& is_key,
        std::string& err
    ) {
        if (!enc_) {
            err = "OpenH264 encoder not initialized";
            return false;
        }

        if (src_w == enc_w_ && src_h == enc_h_) {
            bgra_to_i420_exact(bgra, bgra_stride, enc_w_, enc_h_, y_plane_.data(), u_plane_.data(), v_plane_.data());
        } else {
            bgra_scale_to_i420(
                bgra, bgra_stride, src_w, src_h, enc_w_, enc_h_,
                y_plane_.data(), u_plane_.data(), v_plane_.data(),
                scale_x_idx_, scale_x_frac_
            );
        }

        if (force_idr) {
            enc_->ForceIntraFrame(true);
        }

        SSourcePicture pic{};
        pic.iPicWidth = enc_w_;
        pic.iPicHeight = enc_h_;
        pic.iColorFormat = videoFormatI420;
        pic.iStride[0] = enc_w_;
        pic.iStride[1] = enc_w_ / 2;
        pic.iStride[2] = enc_w_ / 2;
        pic.pData[0] = y_plane_.data();
        pic.pData[1] = u_plane_.data();
        pic.pData[2] = v_plane_.data();
        pic.uiTimeStamp = pts_ms;

        SFrameBSInfo bsi{};
        int rc = enc_->EncodeFrame(&pic, &bsi);
        if (rc != cmResultSuccess) {
            err = "OpenH264 EncodeFrame failed (rc=" + std::to_string(rc) + ")";
            return false;
        }

        out.clear();
        is_key = false;
        if (bsi.eFrameType == videoFrameTypeSkip || bsi.eFrameType == videoFrameTypeInvalid) {
            return true;
        }

        size_t total = 0;
        for (int l = 0; l < bsi.iLayerNum; ++l) {
            const SLayerBSInfo& layer = bsi.sLayerInfo[l];
            for (int n = 0; n < layer.iNalCount; ++n) {
                total += static_cast<size_t>(layer.pNalLengthInByte[n]);
            }
        }
        out.reserve(total);
        for (int l = 0; l < bsi.iLayerNum; ++l) {
            const SLayerBSInfo& layer = bsi.sLayerInfo[l];
            size_t nal_sum = 0;
            for (int n = 0; n < layer.iNalCount; ++n) {
                nal_sum += static_cast<size_t>(layer.pNalLengthInByte[n]);
            }
            out.insert(out.end(), layer.pBsBuf, layer.pBsBuf + nal_sum);
        }

        is_key = (bsi.eFrameType == videoFrameTypeIDR) || contains_idr_nal(out.data(), out.size());
        return true;
    }

    void destroy() {
        if (enc_) {
            enc_->Uninitialize();
            WelsDestroySVCEncoder(enc_);
            enc_ = nullptr;
        }
        y_plane_.clear();
        u_plane_.clear();
        v_plane_.clear();
        scale_x_idx_.clear();
        scale_x_frac_.clear();
    }

private:
    ISVCEncoder* enc_ = nullptr;
    int32_t enc_w_ = 0;
    int32_t enc_h_ = 0;
    std::vector<uint8_t> y_plane_;
    std::vector<uint8_t> u_plane_;
    std::vector<uint8_t> v_plane_;
    std::vector<int32_t> scale_x_idx_;
    std::vector<int32_t> scale_x_frac_;
};

// ---------------------------------------------------------------------------
// NVIDIA NVENC Hardware Encoder (zero-copy D3D11 VRAM via nvEncodeAPI64.dll)
// ---------------------------------------------------------------------------
class NvencEncoder {
public:
    ~NvencEncoder() { destroy(); }

    bool init(
        ID3D11Device* device,
        ID3D11Texture2D* input_tex,
        int32_t enc_w,
        int32_t enc_h,
        int32_t fps,
        int32_t max_bitrate,
        int32_t min_bitrate,
        int32_t gop,
        std::string& err
    ) {
        destroy();

        dll_ = LoadLibraryW(L"nvEncodeAPI64.dll");
        if (!dll_) {
            err = "nvEncodeAPI64.dll not present";
            return false;
        }

        using FnGetMaxVer = NVENCSTATUS(NVENCAPI*)(uint32_t*);
        using FnCreateInst = NVENCSTATUS(NVENCAPI*)(NV_ENCODE_API_FUNCTION_LIST*);

        auto fn_ver = reinterpret_cast<FnGetMaxVer>(reinterpret_cast<void*>(GetProcAddress(dll_, "NvEncodeAPIGetMaxSupportedVersion")));
        auto fn_create = reinterpret_cast<FnCreateInst>(reinterpret_cast<void*>(GetProcAddress(dll_, "NvEncodeAPICreateInstance")));
        if (!fn_ver || !fn_create) {
            err = "NVENC exports missing";
            destroy();
            return false;
        }

        uint32_t max_ver = 0;
        if (fn_ver(&max_ver) != NV_ENC_SUCCESS) {
            err = "NvEncodeAPIGetMaxSupportedVersion failed";
            destroy();
            return false;
        }

        fn_.version = NV_ENCODE_API_FUNCTION_LIST_VER;
        if (fn_create(&fn_) != NV_ENC_SUCCESS) {
            err = "NvEncodeAPICreateInstance failed";
            destroy();
            return false;
        }

        NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS open_params{};
        open_params.version = NV_ENC_OPEN_ENCODE_SESSION_EX_PARAMS_VER;
        open_params.deviceType = NV_ENC_DEVICE_TYPE_DIRECTX;
        open_params.device = device;
        open_params.apiVersion = NVENCAPI_VERSION;

        NVENCSTATUS st = fn_.nvEncOpenEncodeSessionEx(&open_params, &encoder_);
        if (st != NV_ENC_SUCCESS || !encoder_) {
            err = "nvEncOpenEncodeSessionEx failed (status=" + std::to_string(st) + ")";
            destroy();
            return false;
        }

        NV_ENC_PRESET_CONFIG preset_cfg{};
        preset_cfg.version = NV_ENC_PRESET_CONFIG_VER;
        preset_cfg.presetCfg.version = NV_ENC_CONFIG_VER;

        GUID preset = NV_ENC_PRESET_P1_GUID;
        NV_ENC_TUNING_INFO tuning = NV_ENC_TUNING_INFO_ULTRA_LOW_LATENCY;

        st = fn_.nvEncGetEncodePresetConfigEx(encoder_, NV_ENC_CODEC_H264_GUID, preset, tuning, &preset_cfg);
        if (st != NV_ENC_SUCCESS) {
            err = "nvEncGetEncodePresetConfigEx failed (status=" + std::to_string(st) + ")";
            destroy();
            return false;
        }

        NV_ENC_CONFIG enc_cfg = preset_cfg.presetCfg;
        enc_cfg.version = NV_ENC_CONFIG_VER;
        enc_cfg.profileGUID = NV_ENC_H264_PROFILE_BASELINE_GUID;
        enc_cfg.gopLength = static_cast<uint32_t>(std::max(gop * 2, 120));
        enc_cfg.frameIntervalP = 1; // I/P only: zero B-frame reordering latency

        (void)fps;
        (void)min_bitrate;
        const uint32_t max_br = static_cast<uint32_t>(std::max(max_bitrate, 500000));
        enc_cfg.rcParams.rateControlMode = NV_ENC_PARAMS_RC_VBR;
        enc_cfg.rcParams.averageBitRate = max_br;
        enc_cfg.rcParams.maxBitRate = max_br * 3 / 2;
        enc_cfg.rcParams.vbvBufferSize = max_br;
        enc_cfg.rcParams.vbvInitialDelay = enc_cfg.rcParams.vbvBufferSize;
        enc_cfg.rcParams.zeroReorderDelay = 1;
        enc_cfg.rcParams.enableAQ = 1;
        enc_cfg.rcParams.aqStrength = 8;
        enc_cfg.rcParams.enableMaxQP = 1;
        enc_cfg.rcParams.maxQP = {36, 38, 34};
        enc_cfg.rcParams.lowDelayKeyFrameScale = 0;

        enc_cfg.encodeCodecConfig.h264Config.idrPeriod = enc_cfg.gopLength;
        enc_cfg.encodeCodecConfig.h264Config.maxNumRefFrames = 1;
        enc_cfg.encodeCodecConfig.h264Config.repeatSPSPPS = 1;
        enc_cfg.encodeCodecConfig.h264Config.disableSPSPPS = 0;
        enc_cfg.encodeCodecConfig.h264Config.outputAUD = 0;
        enc_cfg.encodeCodecConfig.h264Config.chromaFormatIDC = 1;

        NV_ENC_INITIALIZE_PARAMS init_params{};
        init_params.version = NV_ENC_INITIALIZE_PARAMS_VER;
        init_params.encodeGUID = NV_ENC_CODEC_H264_GUID;
        init_params.presetGUID = preset;
        init_params.tuningInfo = tuning;
        init_params.encodeWidth = static_cast<uint32_t>(enc_w);
        init_params.encodeHeight = static_cast<uint32_t>(enc_h);
        init_params.darWidth = static_cast<uint32_t>(enc_w);
        init_params.darHeight = static_cast<uint32_t>(enc_h);
        init_params.frameRateNum = static_cast<uint32_t>(std::max(fps, 1));
        init_params.frameRateDen = 1;
        init_params.enablePTD = 1;
        init_params.encodeConfig = &enc_cfg;
        init_params.maxEncodeWidth = static_cast<uint32_t>(enc_w);
        init_params.maxEncodeHeight = static_cast<uint32_t>(enc_h);

        st = fn_.nvEncInitializeEncoder(encoder_, &init_params);
        if (st != NV_ENC_SUCCESS) {
            err = "nvEncInitializeEncoder failed (status=" + std::to_string(st) + ")";
            destroy();
            return false;
        }

        NV_ENC_REGISTER_RESOURCE reg{};
        reg.version = NV_ENC_REGISTER_RESOURCE_VER;
        reg.resourceType = NV_ENC_INPUT_RESOURCE_TYPE_DIRECTX;
        reg.width = static_cast<uint32_t>(enc_w);
        reg.height = static_cast<uint32_t>(enc_h);
        reg.resourceToRegister = input_tex;
        reg.bufferFormat = NV_ENC_BUFFER_FORMAT_ARGB;
        reg.bufferUsage = NV_ENC_INPUT_IMAGE;

        st = fn_.nvEncRegisterResource(encoder_, &reg);
        if (st != NV_ENC_SUCCESS) {
            err = "nvEncRegisterResource failed (status=" + std::to_string(st) + ")";
            destroy();
            return false;
        }
        reg_res_ = reg.registeredResource;

        NV_ENC_CREATE_BITSTREAM_BUFFER bs{};
        bs.version = NV_ENC_CREATE_BITSTREAM_BUFFER_VER;
        st = fn_.nvEncCreateBitstreamBuffer(encoder_, &bs);
        if (st != NV_ENC_SUCCESS) {
            err = "nvEncCreateBitstreamBuffer failed (status=" + std::to_string(st) + ")";
            destroy();
            return false;
        }
        bs_buf_ = bs.bitstreamBuffer;

        enc_w_ = enc_w;
        enc_h_ = enc_h;
        return true;
    }

    bool encode_registered_texture(
        bool force_idr,
        uint64_t pts,
        std::vector<uint8_t>& out,
        bool& is_key,
        std::string& err
    ) {
        if (!encoder_ || !reg_res_ || !bs_buf_) {
            err = "NVENC encoder not initialized";
            return false;
        }

        NV_ENC_MAP_INPUT_RESOURCE map{};
        map.version = NV_ENC_MAP_INPUT_RESOURCE_VER;
        map.registeredResource = reg_res_;
        NVENCSTATUS st = fn_.nvEncMapInputResource(encoder_, &map);
        if (st != NV_ENC_SUCCESS) {
            err = "nvEncMapInputResource failed (status=" + std::to_string(st) + ")";
            return false;
        }

        NV_ENC_PIC_PARAMS pic{};
        pic.version = NV_ENC_PIC_PARAMS_VER;
        pic.inputBuffer = map.mappedResource;
        pic.bufferFmt = map.mappedBufferFmt;
        pic.inputWidth = static_cast<uint32_t>(enc_w_);
        pic.inputHeight = static_cast<uint32_t>(enc_h_);
        pic.outputBitstream = bs_buf_;
        pic.pictureStruct = NV_ENC_PIC_STRUCT_FRAME;
        pic.inputTimeStamp = pts;
        if (force_idr) {
            pic.encodePicFlags = NV_ENC_PIC_FLAG_FORCEIDR | NV_ENC_PIC_FLAG_OUTPUT_SPSPPS;
        }

        st = fn_.nvEncEncodePicture(encoder_, &pic);
        fn_.nvEncUnmapInputResource(encoder_, map.mappedResource);
        if (st != NV_ENC_SUCCESS) {
            err = "nvEncEncodePicture failed (status=" + std::to_string(st) + ")";
            return false;
        }

        NV_ENC_LOCK_BITSTREAM lock{};
        lock.version = NV_ENC_LOCK_BITSTREAM_VER;
        lock.outputBitstream = bs_buf_;
        st = fn_.nvEncLockBitstream(encoder_, &lock);
        if (st != NV_ENC_SUCCESS) {
            err = "nvEncLockBitstream failed (status=" + std::to_string(st) + ")";
            return false;
        }

        const uint8_t* ptr = static_cast<const uint8_t*>(lock.bitstreamBufferPtr);
        out.assign(ptr, ptr + lock.bitstreamSizeInBytes);
        is_key = (lock.pictureType == NV_ENC_PIC_TYPE_IDR) || contains_idr_nal(out.data(), out.size());
        fn_.nvEncUnlockBitstream(encoder_, bs_buf_);
        return true;
    }

    void destroy() {
        if (encoder_) {
            if (bs_buf_) {
                fn_.nvEncDestroyBitstreamBuffer(encoder_, bs_buf_);
                bs_buf_ = nullptr;
            }
            if (reg_res_) {
                fn_.nvEncUnregisterResource(encoder_, reg_res_);
                reg_res_ = nullptr;
            }
            fn_.nvEncDestroyEncoder(encoder_);
            encoder_ = nullptr;
        }
        if (dll_) {
            FreeLibrary(dll_);
            dll_ = nullptr;
        }
        std::memset(&fn_, 0, sizeof(fn_));
    }

private:
    HMODULE dll_ = nullptr;
    NV_ENCODE_API_FUNCTION_LIST fn_{};
    void* encoder_ = nullptr;
    NV_ENC_REGISTERED_PTR reg_res_ = nullptr;
    NV_ENC_OUTPUT_PTR bs_buf_ = nullptr;
    int32_t enc_w_ = 0;
    int32_t enc_h_ = 0;
};

// ---------------------------------------------------------------------------
// DXGI Desktop Duplication Capture (GPU VRAM + optional VideoProcessor scale)
// ---------------------------------------------------------------------------
class DxgiCapture {
public:
    ~DxgiCapture() { destroy(); }

    bool init(const DeskriftConfig& cfg, std::string& err) {
        destroy();

        IDXGIFactory1* factory = nullptr;
        HRESULT hr = CreateDXGIFactory1(__uuidof(IDXGIFactory1), reinterpret_cast<void**>(&factory));
        if (FAILED(hr) || !factory) {
            err = format_hresult("CreateDXGIFactory1 failed", hr);
            return false;
        }

        IDXGIAdapter1* chosen_adapter = nullptr;
        IDXGIOutput* chosen_output = nullptr;
        DXGI_OUTPUT_DESC chosen_desc{};
        int best_score = -1;
        int attached_idx = 0;

        for (UINT a = 0;; ++a) {
            IDXGIAdapter1* adapter = nullptr;
            if (factory->EnumAdapters1(a, &adapter) == DXGI_ERROR_NOT_FOUND) break;

            for (UINT o = 0;; ++o) {
                IDXGIOutput* output = nullptr;
                if (adapter->EnumOutputs(o, &output) == DXGI_ERROR_NOT_FOUND) break;

                DXGI_OUTPUT_DESC desc{};
                if (SUCCEEDED(output->GetDesc(&desc)) && desc.AttachedToDesktop) {
                    const int w = desc.DesktopCoordinates.right - desc.DesktopCoordinates.left;
                    const int h = desc.DesktopCoordinates.bottom - desc.DesktopCoordinates.top;
                    int score = 0;
                    if (cfg.width > 0 && cfg.height > 0) {
                        if (desc.DesktopCoordinates.left == cfg.left &&
                            desc.DesktopCoordinates.top == cfg.top &&
                            w == cfg.width && h == cfg.height) {
                            score = 1000;
                        } else {
                            int ix0 = std::max<int>(desc.DesktopCoordinates.left, cfg.left);
                            int iy0 = std::max<int>(desc.DesktopCoordinates.top, cfg.top);
                            int ix1 = std::min<int>(desc.DesktopCoordinates.right, cfg.left + cfg.width);
                            int iy1 = std::min<int>(desc.DesktopCoordinates.bottom, cfg.top + cfg.height);
                            if (ix1 > ix0 && iy1 > iy0) {
                                score = 500 + (attached_idx == cfg.output_idx ? 50 : 0);
                            }
                        }
                    }
                    if (score == 0 && attached_idx == cfg.output_idx) {
                        score = 200;
                    }
                    if (score == 0 && best_score < 0) {
                        score = 10;
                    }

                    if (score > best_score) {
                        best_score = score;
                        safe_release(chosen_output);
                        safe_release(chosen_adapter);
                        chosen_adapter = adapter;
                        chosen_adapter->AddRef();
                        chosen_output = output;
                        chosen_output->AddRef();
                        chosen_desc = desc;
                    }
                    ++attached_idx;
                }
                output->Release();
            }
            adapter->Release();
        }
        factory->Release();

        if (!chosen_adapter || !chosen_output) {
            err = "No attached DXGI desktop output found";
            return false;
        }

        cap_w_ = chosen_desc.DesktopCoordinates.right - chosen_desc.DesktopCoordinates.left;
        cap_h_ = chosen_desc.DesktopCoordinates.bottom - chosen_desc.DesktopCoordinates.top;
        if (cap_w_ < 16 || cap_h_ < 16) {
            safe_release(chosen_output);
            safe_release(chosen_adapter);
            err = "Invalid DXGI desktop dimensions";
            return false;
        }

        const UINT flags = D3D11_CREATE_DEVICE_BGRA_SUPPORT | D3D11_CREATE_DEVICE_VIDEO_SUPPORT;
        D3D_FEATURE_LEVEL fl = D3D_FEATURE_LEVEL_11_0;
        hr = D3D11CreateDevice(
            chosen_adapter, D3D_DRIVER_TYPE_UNKNOWN, nullptr, flags,
            &fl, 1, D3D11_SDK_VERSION, &device_, nullptr, &ctx_
        );
        if (FAILED(hr) || !device_ || !ctx_) {
            hr = D3D11CreateDevice(
                chosen_adapter, D3D_DRIVER_TYPE_UNKNOWN, nullptr, D3D11_CREATE_DEVICE_BGRA_SUPPORT,
                &fl, 1, D3D11_SDK_VERSION, &device_, nullptr, &ctx_
            );
        }
        safe_release(chosen_adapter);
        if (FAILED(hr) || !device_ || !ctx_) {
            safe_release(chosen_output);
            err = format_hresult("D3D11CreateDevice failed", hr);
            destroy();
            return false;
        }

        IDXGIOutput1* out1 = nullptr;
        hr = chosen_output->QueryInterface(__uuidof(IDXGIOutput1), reinterpret_cast<void**>(&out1));
        safe_release(chosen_output);
        if (FAILED(hr) || !out1) {
            err = format_hresult("QueryInterface(IDXGIOutput1) failed", hr);
            destroy();
            return false;
        }

        hr = out1->DuplicateOutput(device_, &dupl_);
        out1->Release();
        if (FAILED(hr) || !dupl_) {
            err = format_hresult("DuplicateOutput failed", hr);
            destroy();
            return false;
        }

        if (cfg.scale_width > 0 && cap_w_ > cfg.scale_width) {
            enc_w_ = make_even(cfg.scale_width);
            enc_h_ = make_even(static_cast<int32_t>((static_cast<int64_t>(cap_h_) * enc_w_) / cap_w_));
        } else {
            enc_w_ = make_even(cap_w_);
            enc_h_ = make_even(cap_h_);
        }

        // Create GPU render-target texture sized to enc_w_ x enc_h_ for NVENC zero-copy
        D3D11_TEXTURE2D_DESC td{};
        td.Width = static_cast<UINT>(enc_w_);
        td.Height = static_cast<UINT>(enc_h_);
        td.MipLevels = 1;
        td.ArraySize = 1;
        td.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        td.SampleDesc.Count = 1;
        td.Usage = D3D11_USAGE_DEFAULT;
        td.BindFlags = D3D11_BIND_RENDER_TARGET | D3D11_BIND_SHADER_RESOURCE;

        hr = device_->CreateTexture2D(&td, nullptr, &enc_tex_);
        if (FAILED(hr) || !enc_tex_) {
            err = format_hresult("CreateTexture2D(enc_tex) failed", hr);
            destroy();
            return false;
        }

        return true;
    }

    // Ensures staging texture exists (allocated lazily only when CPU OpenH264 path is used)
    bool ensure_staging(std::string& err) {
        if (staging_tex_) return true;
        D3D11_TEXTURE2D_DESC td{};
        td.Width = static_cast<UINT>(cap_w_);
        td.Height = static_cast<UINT>(cap_h_);
        td.MipLevels = 1;
        td.ArraySize = 1;
        td.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
        td.SampleDesc.Count = 1;
        td.Usage = D3D11_USAGE_STAGING;
        td.CPUAccessFlags = D3D11_CPU_ACCESS_READ;
        HRESULT hr = device_->CreateTexture2D(&td, nullptr, &staging_tex_);
        if (FAILED(hr) || !staging_tex_) {
            err = format_hresult("CreateTexture2D(staging_tex) failed", hr);
            return false;
        }
        return true;
    }

    // Acquires next changed frame into enc_tex_ (or into staging_tex_ if !for_nvenc).
    // Returns: 1 = new frame captured, 0 = idle timeout (no pixel change), -1 = fatal/access lost.
    int acquire(int32_t timeout_ms, bool for_nvenc, std::string& err) {
        DXGI_OUTDUPL_FRAME_INFO fi{};
        IDXGIResource* res = nullptr;
        HRESULT hr = dupl_->AcquireNextFrame(static_cast<UINT>(std::max(timeout_ms, 0)), &fi, &res);
        if (hr == DXGI_ERROR_WAIT_TIMEOUT) {
            return 0;
        }
        if (FAILED(hr)) {
            err = format_hresult("AcquireNextFrame failed", hr);
            return -1;
        }

        // Skip mouse-only metadata updates after we have the initial desktop image.
        const bool pixels_changed = !has_frame_ || fi.AccumulatedFrames > 0;
        if (!pixels_changed) {
            safe_release(res);
            dupl_->ReleaseFrame();
            return 0;
        }

        ID3D11Texture2D* src_tex = nullptr;
        hr = res->QueryInterface(__uuidof(ID3D11Texture2D), reinterpret_cast<void**>(&src_tex));
        safe_release(res);
        if (FAILED(hr) || !src_tex) {
            dupl_->ReleaseFrame();
            err = format_hresult("QueryInterface(ID3D11Texture2D) failed", hr);
            return -1;
        }

        bool copied = true;
        if (for_nvenc) {
            copied = copy_to_enc_tex(src_tex, err);
        } else {
            if (!ensure_staging(err)) {
                copied = false;
            } else {
                D3D11_TEXTURE2D_DESC sd{};
                src_tex->GetDesc(&sd);
                if (sd.Format == DXGI_FORMAT_B8G8R8A8_UNORM) {
                    ctx_->CopyResource(staging_tex_, src_tex);
                } else {
                    // Convert non-BGRA (e.g. HDR R16G16B16A16) through VideoProcessor -> staging
                    copied = copy_via_vp_to_staging(src_tex, sd.Width, sd.Height, err);
                }
            }
        }

        src_tex->Release();
        dupl_->ReleaseFrame();
        if (!copied) return -1;

        has_frame_ = true;
        return 1;
    }

    bool map_staging(D3D11_MAPPED_SUBRESOURCE& mapped, std::string& err) {
        HRESULT hr = ctx_->Map(staging_tex_, 0, D3D11_MAP_READ, 0, &mapped);
        if (FAILED(hr)) {
            err = format_hresult("Map(staging_tex) failed", hr);
            return false;
        }
        return true;
    }

    void unmap_staging() {
        ctx_->Unmap(staging_tex_, 0);
    }

    ID3D11Device* device() const { return device_; }
    ID3D11Texture2D* enc_tex() const { return enc_tex_; }
    bool has_frame() const { return has_frame_; }
    int32_t cap_w() const { return cap_w_; }
    int32_t cap_h() const { return cap_h_; }
    int32_t enc_w() const { return enc_w_; }
    int32_t enc_h() const { return enc_h_; }

    void destroy() {
        safe_release(vp_out_view_);
        safe_release(vp_);
        safe_release(vp_enum_);
        safe_release(video_ctx_);
        safe_release(video_dev_);
        safe_release(staging_tex_);
        safe_release(enc_tex_);
        safe_release(dupl_);
        safe_release(ctx_);
        safe_release(device_);
        has_frame_ = false;
    }

private:
    bool ensure_video_processor(UINT in_w, UINT in_h, UINT out_w, UINT out_h, ID3D11Texture2D* target_tex, std::string& err) {
        if (vp_ && vp_in_w_ == in_w && vp_in_h_ == in_h && vp_target_ == target_tex) {
            return true;
        }
        safe_release(vp_out_view_);
        safe_release(vp_);
        safe_release(vp_enum_);
        safe_release(video_ctx_);
        safe_release(video_dev_);

        HRESULT hr = device_->QueryInterface(__uuidof(ID3D11VideoDevice), reinterpret_cast<void**>(&video_dev_));
        if (FAILED(hr) || !video_dev_) {
            err = format_hresult("ID3D11VideoDevice unavailable", hr);
            return false;
        }
        hr = ctx_->QueryInterface(__uuidof(ID3D11VideoContext), reinterpret_cast<void**>(&video_ctx_));
        if (FAILED(hr) || !video_ctx_) {
            err = format_hresult("ID3D11VideoContext unavailable", hr);
            return false;
        }

        D3D11_VIDEO_PROCESSOR_CONTENT_DESC cdesc{};
        cdesc.InputFrameFormat = D3D11_VIDEO_FRAME_FORMAT_PROGRESSIVE;
        cdesc.InputWidth = in_w;
        cdesc.InputHeight = in_h;
        cdesc.OutputWidth = out_w;
        cdesc.OutputHeight = out_h;
        cdesc.Usage = D3D11_VIDEO_USAGE_PLAYBACK_NORMAL;

        hr = video_dev_->CreateVideoProcessorEnumerator(&cdesc, &vp_enum_);
        if (FAILED(hr) || !vp_enum_) {
            err = format_hresult("CreateVideoProcessorEnumerator failed", hr);
            return false;
        }
        hr = video_dev_->CreateVideoProcessor(vp_enum_, 0, &vp_);
        if (FAILED(hr) || !vp_) {
            err = format_hresult("CreateVideoProcessor failed", hr);
            return false;
        }

        D3D11_VIDEO_PROCESSOR_OUTPUT_VIEW_DESC ovd{};
        ovd.ViewDimension = D3D11_VPOV_DIMENSION_TEXTURE2D;
        hr = video_dev_->CreateVideoProcessorOutputView(target_tex, vp_enum_, &ovd, &vp_out_view_);
        if (FAILED(hr) || !vp_out_view_) {
            err = format_hresult("CreateVideoProcessorOutputView failed", hr);
            return false;
        }

        vp_in_w_ = in_w;
        vp_in_h_ = in_h;
        vp_target_ = target_tex;
        return true;
    }

    bool copy_to_enc_tex(ID3D11Texture2D* src_tex, std::string& err) {
        D3D11_TEXTURE2D_DESC sd{};
        src_tex->GetDesc(&sd);

        const bool same_size = (static_cast<int32_t>(sd.Width) == enc_w_ && static_cast<int32_t>(sd.Height) == enc_h_);
        const bool crop_only = (cap_w_ == enc_w_ || cap_w_ == enc_w_ + 1) && (cap_h_ == enc_h_ || cap_h_ == enc_h_ + 1);
        if (sd.Format == DXGI_FORMAT_B8G8R8A8_UNORM && (same_size || crop_only)) {
            D3D11_BOX box{0, 0, 0, static_cast<UINT>(enc_w_), static_cast<UINT>(enc_h_), 1};
            ctx_->CopySubresourceRegion(enc_tex_, 0, 0, 0, 0, src_tex, 0, &box);
            return true;
        }

        if (!ensure_video_processor(sd.Width, sd.Height, static_cast<UINT>(enc_w_), static_cast<UINT>(enc_h_), enc_tex_, err)) {
            return false;
        }

        D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC ivd{};
        ivd.ViewDimension = D3D11_VPIV_DIMENSION_TEXTURE2D;
        ID3D11VideoProcessorInputView* in_view = nullptr;
        HRESULT hr = video_dev_->CreateVideoProcessorInputView(src_tex, vp_enum_, &ivd, &in_view);
        if (FAILED(hr) || !in_view) {
            err = format_hresult("CreateVideoProcessorInputView failed", hr);
            return false;
        }

        D3D11_VIDEO_PROCESSOR_STREAM stream{};
        stream.Enable = TRUE;
        stream.pInputSurface = in_view;
        hr = video_ctx_->VideoProcessorBlt(vp_, vp_out_view_, 0, 1, &stream);
        in_view->Release();
        if (FAILED(hr)) {
            err = format_hresult("VideoProcessorBlt failed", hr);
            return false;
        }
        return true;
    }

    bool copy_via_vp_to_staging(ID3D11Texture2D* src_tex, UINT in_w, UINT in_h, std::string& err) {
        if (!conv_tex_) {
            D3D11_TEXTURE2D_DESC td{};
            td.Width = static_cast<UINT>(cap_w_);
            td.Height = static_cast<UINT>(cap_h_);
            td.MipLevels = 1;
            td.ArraySize = 1;
            td.Format = DXGI_FORMAT_B8G8R8A8_UNORM;
            td.SampleDesc.Count = 1;
            td.Usage = D3D11_USAGE_DEFAULT;
            td.BindFlags = D3D11_BIND_RENDER_TARGET;
            HRESULT hr = device_->CreateTexture2D(&td, nullptr, &conv_tex_);
            if (FAILED(hr) || !conv_tex_) {
                err = format_hresult("CreateTexture2D(conv_tex) failed", hr);
                return false;
            }
        }
        if (!ensure_video_processor(in_w, in_h, static_cast<UINT>(cap_w_), static_cast<UINT>(cap_h_), conv_tex_, err)) {
            return false;
        }
        D3D11_VIDEO_PROCESSOR_INPUT_VIEW_DESC ivd{};
        ivd.ViewDimension = D3D11_VPIV_DIMENSION_TEXTURE2D;
        ID3D11VideoProcessorInputView* in_view = nullptr;
        HRESULT hr = video_dev_->CreateVideoProcessorInputView(src_tex, vp_enum_, &ivd, &in_view);
        if (FAILED(hr) || !in_view) {
            err = format_hresult("CreateVideoProcessorInputView(conv) failed", hr);
            return false;
        }
        D3D11_VIDEO_PROCESSOR_STREAM stream{};
        stream.Enable = TRUE;
        stream.pInputSurface = in_view;
        hr = video_ctx_->VideoProcessorBlt(vp_, vp_out_view_, 0, 1, &stream);
        in_view->Release();
        if (FAILED(hr)) {
            err = format_hresult("VideoProcessorBlt(conv) failed", hr);
            return false;
        }
        ctx_->CopyResource(staging_tex_, conv_tex_);
        return true;
    }

    ID3D11Device* device_ = nullptr;
    ID3D11DeviceContext* ctx_ = nullptr;
    IDXGIOutputDuplication* dupl_ = nullptr;
    ID3D11Texture2D* enc_tex_ = nullptr;
    ID3D11Texture2D* staging_tex_ = nullptr;
    ID3D11Texture2D* conv_tex_ = nullptr;

    ID3D11VideoDevice* video_dev_ = nullptr;
    ID3D11VideoContext* video_ctx_ = nullptr;
    ID3D11VideoProcessorEnumerator* vp_enum_ = nullptr;
    ID3D11VideoProcessor* vp_ = nullptr;
    ID3D11VideoProcessorOutputView* vp_out_view_ = nullptr;
    ID3D11Texture2D* vp_target_ = nullptr;
    UINT vp_in_w_ = 0;
    UINT vp_in_h_ = 0;

    int32_t cap_w_ = 0;
    int32_t cap_h_ = 0;
    int32_t enc_w_ = 0;
    int32_t enc_h_ = 0;
    bool has_frame_ = false;
};

// ---------------------------------------------------------------------------
// GDI BitBlt Capture Fallback (works inside Windows Sandbox / RDP / no-DXGI)
// ---------------------------------------------------------------------------
class GdiCapture {
public:
    ~GdiCapture() { destroy(); }

    bool init(const DeskriftConfig& cfg, std::string& err) {
        destroy();

        left_ = cfg.left;
        top_ = cfg.top;
        cap_w_ = cfg.width;
        cap_h_ = cfg.height;

        if (cap_w_ <= 0 || cap_h_ <= 0) {
            left_ = GetSystemMetrics(SM_XVIRTUALSCREEN);
            top_ = GetSystemMetrics(SM_YVIRTUALSCREEN);
            cap_w_ = GetSystemMetrics(SM_CXSCREEN);
            cap_h_ = GetSystemMetrics(SM_CYSCREEN);
        }
        if (cap_w_ < 16 || cap_h_ < 16) {
            err = "Invalid GDI capture dimensions";
            return false;
        }

        if (cfg.scale_width > 0 && cap_w_ > cfg.scale_width) {
            enc_w_ = make_even(cfg.scale_width);
            enc_h_ = make_even(static_cast<int32_t>((static_cast<int64_t>(cap_h_) * enc_w_) / cap_w_));
        } else {
            enc_w_ = make_even(cap_w_);
            enc_h_ = make_even(cap_h_);
        }

        screen_dc_ = GetDC(nullptr);
        if (!screen_dc_) {
            err = "GetDC(NULL) failed";
            return false;
        }
        mem_dc_ = CreateCompatibleDC(screen_dc_);
        if (!mem_dc_) {
            err = "CreateCompatibleDC failed";
            destroy();
            return false;
        }

        BITMAPINFO bmi{};
        bmi.bmiHeader.biSize = sizeof(BITMAPINFOHEADER);
        bmi.bmiHeader.biWidth = cap_w_;
        bmi.bmiHeader.biHeight = -cap_h_; // top-down DIB
        bmi.bmiHeader.biPlanes = 1;
        bmi.bmiHeader.biBitCount = 32;
        bmi.bmiHeader.biCompression = BI_RGB;

        void* bits = nullptr;
        dib_ = CreateDIBSection(screen_dc_, &bmi, DIB_RGB_COLORS, &bits, nullptr, 0);
        if (!dib_ || !bits) {
            err = "CreateDIBSection failed";
            destroy();
            return false;
        }
        old_obj_ = SelectObject(mem_dc_, dib_);
        bits_ = static_cast<uint8_t*>(bits);
        stride_ = cap_w_ * 4;
        buf_bytes_ = static_cast<size_t>(stride_) * cap_h_;
        prev_bits_.resize(buf_bytes_);

        // Verify desktop screen read access up front (fails fast on locked/non-interactive sessions).
        if (!BitBlt(mem_dc_, 0, 0, 1, 1, screen_dc_, left_, top_, SRCCOPY | CAPTUREBLT)) {
            DWORD e1 = GetLastError();
            if (e1 == ERROR_ACCESS_DENIED || !BitBlt(mem_dc_, 0, 0, 1, 1, screen_dc_, left_, top_, SRCCOPY)) {
                DWORD e2 = (e1 == ERROR_ACCESS_DENIED) ? e1 : GetLastError();
                err = "BitBlt failed (err=" + std::to_string(e2) + ")";
                destroy();
                return false;
            }
        }
        return true;
    }

    // Captures screen into bits_. Returns 1 if changed (or frame 0), 0 if unchanged, -1 on error/resize.
    int capture(int32_t timeout_ms, const HighResTimer& timer, std::string& err) {
        // Detect single-monitor resize immediately (common when resizing Windows Sandbox window).
        if (left_ == 0 && top_ == 0) {
            int sw = GetSystemMetrics(SM_CXSCREEN);
            int sh = GetSystemMetrics(SM_CYSCREEN);
            if (sw > 0 && sh > 0 && (sw != cap_w_ || sh != cap_h_)) {
                err = "GDI screen resolution changed";
                return -1;
            }
        }

        if (!BitBlt(mem_dc_, 0, 0, cap_w_, cap_h_, screen_dc_, left_, top_, SRCCOPY | CAPTUREBLT)) {
            DWORD e1 = GetLastError();
            if (e1 == ERROR_ACCESS_DENIED || !BitBlt(mem_dc_, 0, 0, cap_w_, cap_h_, screen_dc_, left_, top_, SRCCOPY)) {
                DWORD e2 = (e1 == ERROR_ACCESS_DENIED) ? e1 : GetLastError();
                err = "BitBlt failed (err=" + std::to_string(e2) + ")";
                return -1;
            }
        }

        if (!has_frame_ || std::memcmp(bits_, prev_bits_.data(), buf_bytes_) != 0) {
            std::memcpy(prev_bits_.data(), bits_, buf_bytes_);
            has_frame_ = true;
            return 1;
        }

        if (timeout_ms > 0) {
            timer.sleep_us(static_cast<uint64_t>(std::min<int32_t>(timeout_ms, 12)) * 1000ULL);
        }
        return 0;
    }

    const uint8_t* bits() const { return bits_; }
    int32_t stride() const { return stride_; }
    bool has_frame() const { return has_frame_; }
    int32_t cap_w() const { return cap_w_; }
    int32_t cap_h() const { return cap_h_; }
    int32_t enc_w() const { return enc_w_; }
    int32_t enc_h() const { return enc_h_; }

    void destroy() {
        if (mem_dc_) {
            if (old_obj_) {
                SelectObject(mem_dc_, old_obj_);
                old_obj_ = nullptr;
            }
            DeleteDC(mem_dc_);
            mem_dc_ = nullptr;
        }
        if (dib_) {
            DeleteObject(dib_);
            dib_ = nullptr;
        }
        if (screen_dc_) {
            ReleaseDC(nullptr, screen_dc_);
            screen_dc_ = nullptr;
        }
        bits_ = nullptr;
        has_frame_ = false;
        prev_bits_.clear();
    }

private:
    HDC screen_dc_ = nullptr;
    HDC mem_dc_ = nullptr;
    HBITMAP dib_ = nullptr;
    HGDIOBJ old_obj_ = nullptr;
    uint8_t* bits_ = nullptr;
    std::vector<uint8_t> prev_bits_;
    size_t buf_bytes_ = 0;
    int32_t left_ = 0;
    int32_t top_ = 0;
    int32_t cap_w_ = 0;
    int32_t cap_h_ = 0;
    int32_t enc_w_ = 0;
    int32_t enc_h_ = 0;
    int32_t stride_ = 0;
    bool has_frame_ = false;
};

} // namespace

struct DeskriftSession {
    enum class Mode {
        DxgiNvenc,
        DxgiOpenH264,
        GdiOpenH264,
    };

    Mode mode = Mode::GdiOpenH264;
    int32_t enc_w = 0;
    int32_t enc_h = 0;
    int32_t min_interval_us = 16666;
    uint64_t next_emit_us = 0;
    uint64_t start_us = 0;
    HighResTimer wait_timer;
    char backend_name[32]{};
    char last_codec[16]{};

    std::unique_ptr<DxgiCapture> dxgi;
    std::unique_ptr<GdiCapture> gdi;
    std::unique_ptr<NvencEncoder> nvenc;
    std::unique_ptr<OpenH264Encoder> openh264;

    std::vector<uint8_t> packet_buf;
    bool has_pending = false;
    bool pending_is_key = false;

    bool init(const DeskriftConfig& cfg, std::string& err) {
        const int32_t fps = std::clamp(cfg.fps, 1, 120);
        const int32_t max_br = cfg.max_bitrate > 0 ? cfg.max_bitrate : 4000000;
        const int32_t min_br = cfg.min_bitrate > 0 ? cfg.min_bitrate : 1000000;
        const int32_t gop = cfg.gop > 0 ? cfg.gop : 60;
        min_interval_us = 1000000 / fps;
        start_us = qpc_now_us();

        std::string dxgi_err;
        auto dx = std::make_unique<DxgiCapture>();
        if (dx->init(cfg, dxgi_err)) {
            enc_w = dx->enc_w();
            enc_h = dx->enc_h();

            std::string nv_err;
            auto nv = std::make_unique<NvencEncoder>();
            if (nv->init(dx->device(), dx->enc_tex(), enc_w, enc_h, fps, max_br, min_br, gop, nv_err)) {
                mode = Mode::DxgiNvenc;
                dxgi = std::move(dx);
                nvenc = std::move(nv);
                std::snprintf(backend_name, sizeof(backend_name), "dxgi+nvenc");
                return true;
            }

            std::string oh_err;
            auto oh = std::make_unique<OpenH264Encoder>();
            if (oh->init(enc_w, enc_h, fps, max_br, gop, oh_err)) {
                mode = Mode::DxgiOpenH264;
                dxgi = std::move(dx);
                openh264 = std::move(oh);
                std::snprintf(backend_name, sizeof(backend_name), "dxgi+openh264");
                return true;
            }

            err = "DXGI encoders failed (nvenc: " + nv_err + "; openh264: " + oh_err + ")";
            return false;
        }

        // Fall back to GDI BitBlt + OpenH264 (works in Windows Sandbox / RDP / no-GPU)
        std::string gdi_err;
        auto gd = std::make_unique<GdiCapture>();
        if (!gd->init(cfg, gdi_err)) {
            err = "DXGI (" + dxgi_err + ") and GDI (" + gdi_err + ") both failed";
            return false;
        }

        enc_w = gd->enc_w();
        enc_h = gd->enc_h();
        std::string oh_err;
        auto oh = std::make_unique<OpenH264Encoder>();
        if (!oh->init(enc_w, enc_h, fps, max_br, gop, oh_err)) {
            err = "GDI OpenH264 init failed: " + oh_err;
            return false;
        }

        mode = Mode::GdiOpenH264;
        gdi = std::move(gd);
        openh264 = std::move(oh);
        std::snprintf(backend_name, sizeof(backend_name), "gdi+openh264");
        return true;
    }

    int32_t next_frame(
        uint8_t* out_buf,
        int32_t out_cap,
        int32_t timeout_ms,
        bool force_idr,
        DeskriftFrameInfo* info,
        std::string& err
    ) {
        if (has_pending) {
            return flush_pending(out_buf, out_cap, info);
        }

        if (!force_idr && next_emit_us > 0) {
            uint64_t now = qpc_now_us();
            if (now < next_emit_us) {
                wait_timer.sleep_us(next_emit_us - now);
            }
        }

        bool is_key = false;
        const uint64_t pts_ms = (qpc_now_us() - start_us) / 1000;

        if (mode == Mode::DxgiNvenc) {
            int32_t wait_ms = (force_idr && dxgi->has_frame()) ? 0 : timeout_ms;
            int acq = dxgi->acquire(wait_ms, true, err);
            if (acq < 0) return -1;
            if (acq == 0) {
                if (force_idr && dxgi->has_frame()) {
                    // Re-encode cached GPU texture immediately as an IDR frame on idle screen
                } else {
                    return 0;
                }
            }
            if (!nvenc->encode_registered_texture(force_idr, pts_ms, packet_buf, is_key, err)) {
                return -1;
            }
        } else if (mode == Mode::DxgiOpenH264) {
            int32_t wait_ms = (force_idr && dxgi->has_frame()) ? 0 : timeout_ms;
            int acq = dxgi->acquire(wait_ms, false, err);
            if (acq < 0) return -1;
            if (acq == 0 && !(force_idr && dxgi->has_frame())) {
                return 0;
            }
            D3D11_MAPPED_SUBRESOURCE mapped{};
            if (!dxgi->map_staging(mapped, err)) return -1;
            bool ok = openh264->encode_bgra(
                static_cast<const uint8_t*>(mapped.pData),
                static_cast<int32_t>(mapped.RowPitch),
                dxgi->cap_w(),
                dxgi->cap_h(),
                force_idr,
                static_cast<int64_t>(pts_ms),
                packet_buf,
                is_key,
                err
            );
            dxgi->unmap_staging();
            if (!ok) return -1;
        } else {
            int32_t wait_ms = (force_idr && gdi->has_frame()) ? 0 : timeout_ms;
            int cap = gdi->capture(wait_ms, wait_timer, err);
            if (cap < 0) return -1;
            if (cap == 0 && !(force_idr && gdi->has_frame())) {
                return 0;
            }
            if (!openh264->encode_bgra(
                    gdi->bits(), gdi->stride(), gdi->cap_w(), gdi->cap_h(),
                    force_idr, static_cast<int64_t>(pts_ms), packet_buf, is_key, err)) {
                return -1;
            }
        }

        if (packet_buf.empty()) {
            return 0;
        }

        uint64_t done_us = qpc_now_us();
        if (next_emit_us == 0 || done_us > next_emit_us + static_cast<uint64_t>(min_interval_us)) {
            next_emit_us = done_us + static_cast<uint64_t>(min_interval_us);
        } else {
            next_emit_us += static_cast<uint64_t>(min_interval_us);
        }
        if (is_key) {
            extract_avc1_codec(packet_buf.data(), packet_buf.size(), last_codec);
        }
        has_pending = true;
        pending_is_key = is_key;
        return flush_pending(out_buf, out_cap, info);
    }

    int32_t flush_pending(uint8_t* out_buf, int32_t out_cap, DeskriftFrameInfo* info) {
        const int32_t sz = static_cast<int32_t>(packet_buf.size());
        if (info) {
            info->size = sz;
            info->is_key = pending_is_key ? 1 : 0;
            info->width = enc_w;
            info->height = enc_h;
            std::snprintf(info->codec, sizeof(info->codec), "%s", last_codec);
            std::snprintf(info->backend, sizeof(info->backend), "%s", backend_name);
        }
        if (!out_buf || out_cap < sz) {
            return -2;
        }
        std::memcpy(out_buf, packet_buf.data(), static_cast<size_t>(sz));
        has_pending = false;
        return sz;
    }
};

extern "C" {

DESKRIFT_API DeskriftSession* deskrift_session_create(
    const DeskriftConfig* cfg,
    char* err_buf,
    int32_t err_buf_cap
) {
    if (!cfg) {
        write_err(err_buf, err_buf_cap, "null config");
        return nullptr;
    }
    auto sess = std::make_unique<DeskriftSession>();
    std::string err;
    if (!sess->init(*cfg, err)) {
        write_err(err_buf, err_buf_cap, err);
        return nullptr;
    }
    return sess.release();
}

DESKRIFT_API int32_t deskrift_session_next_frame(
    DeskriftSession* sess,
    uint8_t* out_buf,
    int32_t out_cap,
    int32_t timeout_ms,
    int32_t force_idr,
    DeskriftFrameInfo* info,
    char* err_buf,
    int32_t err_buf_cap
) {
    if (!sess) {
        write_err(err_buf, err_buf_cap, "null session");
        return -1;
    }
    std::string err;
    int32_t rc = sess->next_frame(out_buf, out_cap, timeout_ms, force_idr != 0, info, err);
    if (rc < 0 && !err.empty()) {
        write_err(err_buf, err_buf_cap, err);
    }
    return rc;
}

DESKRIFT_API void deskrift_session_destroy(DeskriftSession* sess) {
    delete sess;
}

} // extern "C"
