//go:build cgo

#include "ffmpeg_scrubber.h"

#include <math.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include <libavcodec/avcodec.h>
#include <libavfilter/avfilter.h>
#include <libavfilter/buffersink.h>
#include <libavfilter/buffersrc.h>
#include <libavformat/avformat.h>
#include <libavutil/avutil.h>
#include <libavutil/hwcontext.h>
#include <libavutil/imgutils.h>
#include <libavutil/opt.h>
#include <libavutil/pixdesc.h>
#include <libswscale/swscale.h>

struct FFmpegScrubber {
    AVFormatContext *fmt_ctx;
    int video_stream_idx;
    AVRational time_base;
    int64_t start_time;
    double duration;

    AVBufferRef *hw_device_ctx;
    AVCodecContext *dec_ctx;
    int use_vaapi_dec;

    int src_w;
    int src_h;
    int out_w;
    int out_h;

    // Persistent GPU VAAPI filter graph + hardware MJPEG encoder
    AVFilterGraph *va_graph;
    AVFilterContext *va_src;
    AVFilterContext *va_sink;
    AVCodecContext *va_jpg_enc;
    void *va_hw_frames_data;
    int va_in_w;
    int va_in_h;
    int va_jpg_failed;

    // Fallback CPU swscale + MJPEG encoder
    AVCodecContext *sw_jpg_enc;
    struct SwsContext *sws_ctx;
    int sws_in_w;
    int sws_in_h;
    enum AVPixelFormat sws_in_fmt;
    AVFrame *sw_frame;
    AVFrame *yuv_frame;

    // Reusable scratch structs
    AVPacket *pkt;
    AVPacket *enc_pkt;
    AVFrame *dec_frame;
    AVFrame *best_frame;
    AVFrame *filt_frame;

    int64_t enc_pts_seq;
    int has_last_pts;
    double last_decoded_pts;
    int last_was_fast;
};

static enum AVPixelFormat get_vaapi_format(AVCodecContext *ctx, const enum AVPixelFormat *pix_fmts) {
    (void)ctx;
    for (const enum AVPixelFormat *p = pix_fmts; *p != AV_PIX_FMT_NONE; p++) {
        if (*p == AV_PIX_FMT_VAAPI) {
            return *p;
        }
    }
    return avcodec_default_get_format(ctx, pix_fmts);
}

static void compute_output_dims(int src_w, int src_h, int max_w, int *out_w, int *out_h) {
    int w = src_w > 0 ? src_w : 1280;
    int h = src_h > 0 ? src_h : 720;
    if (max_w > 0 && w > max_w) {
        h = (int)((int64_t)h * max_w / w);
        w = max_w;
    }
    w &= ~1;
    h &= ~1;
    if (w < 2) w = 2;
    if (h < 2) h = 2;
    *out_w = w;
    *out_h = h;
}

static void free_va_encoder(FFmpegScrubber *s) {
    if (s->va_jpg_enc) {
        avcodec_free_context(&s->va_jpg_enc);
    }
    if (s->va_graph) {
        avfilter_graph_free(&s->va_graph);
    }
    s->va_src = NULL;
    s->va_sink = NULL;
    s->va_hw_frames_data = NULL;
    s->va_in_w = 0;
    s->va_in_h = 0;
}

static int ensure_va_encoder(FFmpegScrubber *s, AVFrame *frame) {
    if (s->va_jpg_failed || !frame->hw_frames_ctx) {
        return -1;
    }
    if (s->va_graph && s->va_jpg_enc &&
        s->va_hw_frames_data == frame->hw_frames_ctx->data &&
        s->va_in_w == frame->width && s->va_in_h == frame->height) {
        return 0;
    }

    free_va_encoder(s);

    const AVCodec *enc = avcodec_find_encoder_by_name("mjpeg_vaapi");
    if (!enc) {
        s->va_jpg_failed = 1;
        return -1;
    }

    s->va_graph = avfilter_graph_alloc();
    if (!s->va_graph) {
        s->va_jpg_failed = 1;
        return -1;
    }

    const AVFilter *buffersrc = avfilter_get_by_name("buffer");
    const AVFilter *scale_va = avfilter_get_by_name("scale_vaapi");
    const AVFilter *buffersink = avfilter_get_by_name("buffersink");
    if (!buffersrc || !scale_va || !buffersink) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }

    s->va_src = avfilter_graph_alloc_filter(s->va_graph, buffersrc, "in");
    if (!s->va_src) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }

    AVBufferSrcParameters *par = av_buffersrc_parameters_alloc();
    if (!par) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }
    par->format = frame->format;
    par->width = frame->width;
    par->height = frame->height;
    par->time_base = (AVRational){
        s->time_base.num > 0 ? s->time_base.num : 1,
        s->time_base.den > 0 ? s->time_base.den : 1000
    };
    par->sample_aspect_ratio = (AVRational){
        frame->sample_aspect_ratio.num > 0 ? frame->sample_aspect_ratio.num : 1,
        frame->sample_aspect_ratio.den > 0 ? frame->sample_aspect_ratio.den : 1
    };
    par->hw_frames_ctx = frame->hw_frames_ctx;
    int ret = av_buffersrc_parameters_set(s->va_src, par);
    av_free(par);
    if (ret < 0 || avfilter_init_str(s->va_src, NULL) < 0) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }

    char scale_args[128];
    snprintf(scale_args, sizeof(scale_args), "w=%d:h=%d:format=nv12", s->out_w, s->out_h);
    AVFilterContext *scale_ctx = NULL;
    if (avfilter_graph_create_filter(&scale_ctx, scale_va, "scale", scale_args, NULL, s->va_graph) < 0) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }
    if (s->hw_device_ctx) {
        scale_ctx->hw_device_ctx = av_buffer_ref(s->hw_device_ctx);
    }

    if (avfilter_graph_create_filter(&s->va_sink, buffersink, "out", NULL, NULL, s->va_graph) < 0) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }

    int link_ret = avfilter_link(s->va_src, 0, scale_ctx, 0);
    if (link_ret >= 0) link_ret = avfilter_link(scale_ctx, 0, s->va_sink, 0);
    if (link_ret >= 0) link_ret = avfilter_graph_config(s->va_graph, NULL);
    if (link_ret < 0) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }

    AVBufferRef *out_hw_frames = av_buffersink_get_hw_frames_ctx(s->va_sink);
    if (!out_hw_frames) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }

    s->va_jpg_enc = avcodec_alloc_context3(enc);
    if (!s->va_jpg_enc) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }
    s->va_jpg_enc->width = s->out_w;
    s->va_jpg_enc->height = s->out_h;
    s->va_jpg_enc->pix_fmt = AV_PIX_FMT_VAAPI;
    s->va_jpg_enc->time_base = (AVRational){1, 25};
    s->va_jpg_enc->global_quality = 90;
    s->va_jpg_enc->hw_frames_ctx = av_buffer_ref(out_hw_frames);
    av_opt_set(s->va_jpg_enc->priv_data, "jfif", "1", 0);
    av_opt_set(s->va_jpg_enc->priv_data, "async_depth", "1", 0);

    if (avcodec_open2(s->va_jpg_enc, enc, NULL) < 0) {
        free_va_encoder(s);
        s->va_jpg_failed = 1;
        return -1;
    }

    s->va_hw_frames_data = frame->hw_frames_ctx->data;
    s->va_in_w = frame->width;
    s->va_in_h = frame->height;
    return 0;
}

static int ensure_sw_encoder(FFmpegScrubber *s) {
    if (s->sw_jpg_enc && s->yuv_frame) {
        return 0;
    }
    const AVCodec *enc = avcodec_find_encoder(AV_CODEC_ID_MJPEG);
    if (!enc) {
        return -1;
    }
    s->sw_jpg_enc = avcodec_alloc_context3(enc);
    if (!s->sw_jpg_enc) {
        return -1;
    }
    s->sw_jpg_enc->width = s->out_w;
    s->sw_jpg_enc->height = s->out_h;
    s->sw_jpg_enc->pix_fmt = AV_PIX_FMT_YUVJ420P;
    s->sw_jpg_enc->color_range = AVCOL_RANGE_JPEG;
    s->sw_jpg_enc->time_base = (AVRational){1, 25};
    s->sw_jpg_enc->flags |= AV_CODEC_FLAG_QSCALE;
    s->sw_jpg_enc->global_quality = 3 * FF_QP2LAMBDA;
    s->sw_jpg_enc->strict_std_compliance = FF_COMPLIANCE_UNOFFICIAL;
    s->sw_jpg_enc->thread_count = 1;

    if (avcodec_open2(s->sw_jpg_enc, enc, NULL) < 0) {
        avcodec_free_context(&s->sw_jpg_enc);
        return -1;
    }

    s->yuv_frame = av_frame_alloc();
    if (!s->yuv_frame) {
        avcodec_free_context(&s->sw_jpg_enc);
        return -1;
    }
    s->yuv_frame->format = AV_PIX_FMT_YUVJ420P;
    s->yuv_frame->width = s->out_w;
    s->yuv_frame->height = s->out_h;
    if (av_frame_get_buffer(s->yuv_frame, 32) < 0) {
        av_frame_free(&s->yuv_frame);
        avcodec_free_context(&s->sw_jpg_enc);
        return -1;
    }
    return 0;
}

static int encode_packet_copy(AVCodecContext *enc_ctx, AVFrame *frame, AVPacket *enc_pkt,
                              uint8_t **out_data, size_t *out_size) {
    av_packet_unref(enc_pkt);
    int ret = avcodec_send_frame(enc_ctx, frame);
    if (ret < 0) {
        return -1;
    }
    ret = avcodec_receive_packet(enc_ctx, enc_pkt);
    if (ret < 0 || enc_pkt->size <= 0 || enc_pkt->size > 32 * 1024 * 1024) {
        av_packet_unref(enc_pkt);
        return -1;
    }
    uint8_t *buf = (uint8_t *)malloc((size_t)enc_pkt->size);
    if (!buf) {
        av_packet_unref(enc_pkt);
        return -1;
    }
    memcpy(buf, enc_pkt->data, (size_t)enc_pkt->size);
    *out_data = buf;
    *out_size = (size_t)enc_pkt->size;
    av_packet_unref(enc_pkt);
    return 0;
}

static int encode_frame_jpeg(FFmpegScrubber *s, AVFrame *frame, uint8_t **out_data, size_t *out_size) {
    // Fast 100% GPU path: VAAPI surface -> scale_vaapi (1080p NV12) -> mjpeg_vaapi
    if (frame->format == AV_PIX_FMT_VAAPI && ensure_va_encoder(s, frame) == 0) {
        if (av_buffersrc_add_frame_flags(s->va_src, frame, AV_BUFFERSRC_FLAG_KEEP_REF) >= 0) {
            av_frame_unref(s->filt_frame);
            if (av_buffersink_get_frame(s->va_sink, s->filt_frame) >= 0) {
                s->filt_frame->pts = s->enc_pts_seq++;
                s->filt_frame->pict_type = AV_PICTURE_TYPE_NONE;
                int ok = encode_packet_copy(s->va_jpg_enc, s->filt_frame, s->enc_pkt, out_data, out_size);
                av_frame_unref(s->filt_frame);
                if (ok == 0) {
                    return 0;
                }
            }
        }
        // If GPU JPEG failed at runtime, disable VAAPI JPEG and fall back cleanly to CPU JPEG
        free_va_encoder(s);
        s->va_jpg_failed = 1;
    }

    // CPU fallback path (handles SW frames or VAAPI hwdownload + swscale + mjpeg)
    AVFrame *src = frame;
    if (frame->format == AV_PIX_FMT_VAAPI) {
        av_frame_unref(s->sw_frame);
        if (av_hwframe_transfer_data(s->sw_frame, frame, 0) < 0) {
            return -1;
        }
        src = s->sw_frame;
    }

    if (ensure_sw_encoder(s) < 0) {
        return -1;
    }

    enum AVPixelFormat src_fmt = (enum AVPixelFormat)src->format;
    if (!s->sws_ctx || s->sws_in_w != src->width || s->sws_in_h != src->height || s->sws_in_fmt != src_fmt) {
        s->sws_ctx = sws_getCachedContext(
            s->sws_ctx,
            src->width, src->height, src_fmt,
            s->out_w, s->out_h, AV_PIX_FMT_YUVJ420P,
            SWS_FAST_BILINEAR, NULL, NULL, NULL);
        if (!s->sws_ctx) {
            return -1;
        }
        s->sws_in_w = src->width;
        s->sws_in_h = src->height;
        s->sws_in_fmt = src_fmt;
    }

    if (av_frame_make_writable(s->yuv_frame) < 0) {
        return -1;
    }
    sws_scale(s->sws_ctx,
              (const uint8_t *const *)src->data, src->linesize,
              0, src->height,
              s->yuv_frame->data, s->yuv_frame->linesize);

    s->yuv_frame->pts = s->enc_pts_seq++;
    s->yuv_frame->pict_type = AV_PICTURE_TYPE_NONE;
    s->yuv_frame->quality = s->sw_jpg_enc->global_quality;

    int res = encode_packet_copy(s->sw_jpg_enc, s->yuv_frame, s->enc_pkt, out_data, out_size);
    if (src == s->sw_frame) {
        av_frame_unref(s->sw_frame);
    }
    return res;
}

static double frame_pts_seconds(FFmpegScrubber *s, const AVFrame *frame, double fallback) {
    int64_t ts = frame->best_effort_timestamp;
    if (ts == AV_NOPTS_VALUE) {
        ts = frame->pts;
    }
    if (ts == AV_NOPTS_VALUE) {
        return fallback;
    }
    double sec = (double)(ts - s->start_time) * av_q2d(s->time_base);
    if (sec < 0.0) {
        sec = 0.0;
    }
    return sec;
}

FFmpegScrubber *scrubber_open(const char *media_path, int video_idx, const char *vaapi_device, int max_width) {
    if (!media_path || !media_path[0]) {
        return NULL;
    }

    av_log_set_level(AV_LOG_QUIET);

    FFmpegScrubber *s = (FFmpegScrubber *)calloc(1, sizeof(FFmpegScrubber));
    if (!s) {
        return NULL;
    }
    s->video_stream_idx = -1;

    if (avformat_open_input(&s->fmt_ctx, media_path, NULL, NULL) < 0) {
        scrubber_close(s);
        return NULL;
    }
    if (avformat_find_stream_info(s->fmt_ctx, NULL) < 0) {
        scrubber_close(s);
        return NULL;
    }

    int vcount = 0;
    for (unsigned int i = 0; i < s->fmt_ctx->nb_streams; i++) {
        if (s->fmt_ctx->streams[i]->codecpar->codec_type == AVMEDIA_TYPE_VIDEO) {
            if (vcount == video_idx) {
                s->video_stream_idx = (int)i;
                break;
            }
            vcount++;
        }
    }
    if (s->video_stream_idx < 0) {
        s->video_stream_idx = av_find_best_stream(s->fmt_ctx, AVMEDIA_TYPE_VIDEO, -1, -1, NULL, 0);
        if (s->video_stream_idx < 0) {
            scrubber_close(s);
            return NULL;
        }
    }

    // Discard non-video streams so demuxer skips audio/subtitle packets cleanly!
    for (unsigned int i = 0; i < s->fmt_ctx->nb_streams; i++) {
        if ((int)i != s->video_stream_idx) {
            s->fmt_ctx->streams[i]->discard = AVDISCARD_ALL;
        }
    }

    AVStream *st = s->fmt_ctx->streams[s->video_stream_idx];
    s->time_base = st->time_base;
    s->start_time = (st->start_time != AV_NOPTS_VALUE) ? st->start_time : 0;
    if (s->fmt_ctx->duration != AV_NOPTS_VALUE && s->fmt_ctx->duration > 0) {
        s->duration = (double)s->fmt_ctx->duration / (double)AV_TIME_BASE;
    }

    const AVCodec *dec = avcodec_find_decoder(st->codecpar->codec_id);
    if (!dec) {
        scrubber_close(s);
        return NULL;
    }

    s->dec_ctx = avcodec_alloc_context3(dec);
    if (!s->dec_ctx) {
        scrubber_close(s);
        return NULL;
    }
    if (avcodec_parameters_to_context(s->dec_ctx, st->codecpar) < 0) {
        scrubber_close(s);
        return NULL;
    }

    s->src_w = st->codecpar->width;
    s->src_h = st->codecpar->height;
    compute_output_dims(s->src_w, s->src_h, max_width > 0 ? max_width : 1920, &s->out_w, &s->out_h);

    // Try persistent VAAPI hardware decoding if a device path was provided
    if (vaapi_device && vaapi_device[0]) {
        int supports_vaapi = 0;
        for (int i = 0;; i++) {
            const AVCodecHWConfig *cfg = avcodec_get_hw_config(dec, i);
            if (!cfg) break;
            if ((cfg->methods & AV_CODEC_HW_CONFIG_METHOD_HW_DEVICE_CTX) &&
                cfg->device_type == AV_HWDEVICE_TYPE_VAAPI) {
                supports_vaapi = 1;
                break;
            }
        }
        if (supports_vaapi &&
            av_hwdevice_ctx_create(&s->hw_device_ctx, AV_HWDEVICE_TYPE_VAAPI, vaapi_device, NULL, 0) >= 0) {
            s->dec_ctx->hw_device_ctx = av_buffer_ref(s->hw_device_ctx);
            s->dec_ctx->get_format = get_vaapi_format;
            s->use_vaapi_dec = 1;
        }
    }

    if (!s->use_vaapi_dec) {
        s->dec_ctx->thread_count = 0; // auto threads on CPU
        s->dec_ctx->flags2 |= AV_CODEC_FLAG2_FAST;
    }

    if (avcodec_open2(s->dec_ctx, dec, NULL) < 0) {
        // Retry software-only if VAAPI decoder init failed
        if (s->use_vaapi_dec) {
            avcodec_free_context(&s->dec_ctx);
            av_buffer_unref(&s->hw_device_ctx);
            s->use_vaapi_dec = 0;

            s->dec_ctx = avcodec_alloc_context3(dec);
            if (!s->dec_ctx || avcodec_parameters_to_context(s->dec_ctx, st->codecpar) < 0) {
                scrubber_close(s);
                return NULL;
            }
            s->dec_ctx->thread_count = 0;
            s->dec_ctx->flags2 |= AV_CODEC_FLAG2_FAST;
            if (avcodec_open2(s->dec_ctx, dec, NULL) < 0) {
                scrubber_close(s);
                return NULL;
            }
        } else {
            scrubber_close(s);
            return NULL;
        }
    }

    s->pkt = av_packet_alloc();
    s->enc_pkt = av_packet_alloc();
    s->dec_frame = av_frame_alloc();
    s->best_frame = av_frame_alloc();
    s->filt_frame = av_frame_alloc();
    s->sw_frame = av_frame_alloc();
    if (!s->pkt || !s->enc_pkt || !s->dec_frame || !s->best_frame || !s->filt_frame || !s->sw_frame) {
        scrubber_close(s);
        return NULL;
    }

    return s;
}

static int decode_one_fast(FFmpegScrubber *s, int64_t seek_ts, double target_sec, int skip_nonkey, double *got_pts) {
    s->dec_ctx->skip_frame = skip_nonkey ? AVDISCARD_NONKEY : AVDISCARD_DEFAULT;
    av_seek_frame(s->fmt_ctx, s->video_stream_idx, seek_ts, AVSEEK_FLAG_BACKWARD);
    avcodec_flush_buffers(s->dec_ctx);

    av_frame_unref(s->best_frame);
    int got = 0;
    int packets_read = 0;

    while (!got && packets_read < 600) {
        int r = av_read_frame(s->fmt_ctx, s->pkt);
        if (r < 0) {
            break;
        }
        if (s->pkt->stream_index != s->video_stream_idx) {
            av_packet_unref(s->pkt);
            continue;
        }
        packets_read++;
        int send_ret = avcodec_send_packet(s->dec_ctx, s->pkt);
        av_packet_unref(s->pkt);
        if (send_ret < 0 && send_ret != AVERROR(EAGAIN)) {
            continue;
        }
        while (avcodec_receive_frame(s->dec_ctx, s->dec_frame) == 0) {
            av_frame_move_ref(s->best_frame, s->dec_frame);
            *got_pts = frame_pts_seconds(s, s->best_frame, target_sec);
            got = 1;
            break;
        }
    }

    if (!got) {
        // Flush decoder in case the keyframe is buffered inside
        avcodec_send_packet(s->dec_ctx, NULL);
        if (avcodec_receive_frame(s->dec_ctx, s->dec_frame) == 0) {
            av_frame_move_ref(s->best_frame, s->dec_frame);
            *got_pts = frame_pts_seconds(s, s->best_frame, target_sec);
            got = 1;
        }
    }

    return got ? 0 : -1;
}

int scrubber_extract_frame(FFmpegScrubber *s, double target_sec, int fast_mode,
                           uint8_t **out_data, size_t *out_size, double *out_pts) {
    if (!s || !out_data || !out_size || !out_pts) {
        return -1;
    }
    if (!isfinite(target_sec) || target_sec < 0.0) {
        target_sec = 0.0;
    }
    double max_sec = (s->duration > 0.0) ? s->duration : (86400.0 * 365.0);
    if (target_sec > max_sec) {
        target_sec = max_sec;
    }

    double tb = av_q2d(s->time_base);
    int64_t delta_ts = 0;
    if (tb > 0.0) {
        double raw_ticks = target_sec / tb;
        const double max_ticks = 4.0e18; // safely below INT64_MAX
        if (isfinite(raw_ticks) && raw_ticks > 0.0) {
            if (raw_ticks > max_ticks) {
                raw_ticks = max_ticks;
            }
            delta_ts = (int64_t)raw_ticks;
        }
    }
    int64_t seek_ts = (s->start_time > INT64_MAX - delta_ts)
                          ? INT64_MAX
                          : (s->start_time + delta_ts);

    double best_pts = target_sec;

    if (fast_mode) {
        int ok = decode_one_fast(s, seek_ts, target_sec, 1, &best_pts);
        if (ok < 0) {
            // Retry without AVDISCARD_NONKEY (e.g. seek landed past the final keyframe)
            ok = decode_one_fast(s, seek_ts, target_sec, 0, &best_pts);
        }
        s->last_was_fast = 1;
        s->has_last_pts = 0;
        if (ok < 0) {
            return -1;
        }
    } else {
        s->dec_ctx->skip_frame = AVDISCARD_DEFAULT;
        // Reuse open decoder without seeking for consecutive forward fine-scrubbing!
        int can_continue = s->has_last_pts && !s->last_was_fast &&
                           target_sec >= s->last_decoded_pts - 0.005 &&
                           target_sec <= s->last_decoded_pts + 2.5;
        if (!can_continue) {
            av_seek_frame(s->fmt_ctx, s->video_stream_idx, seek_ts, AVSEEK_FLAG_BACKWARD);
            avcodec_flush_buffers(s->dec_ctx);
        }

        av_frame_unref(s->best_frame);
        int have_best = 0;
        int decoded = 0;
        int done = 0;

        // First drain any already-buffered frames if continuing sequentially
        if (can_continue) {
            while (avcodec_receive_frame(s->dec_ctx, s->dec_frame) == 0) {
                double pts = frame_pts_seconds(s, s->dec_frame, target_sec);
                av_frame_unref(s->best_frame);
                av_frame_move_ref(s->best_frame, s->dec_frame);
                best_pts = pts;
                have_best = 1;
                decoded++;
                if (pts >= target_sec - 0.015) {
                    done = 1;
                    break;
                }
            }
        }

        while (!done && decoded < 450) {
            int r = av_read_frame(s->fmt_ctx, s->pkt);
            if (r < 0) {
                // EOF: flush decoder
                avcodec_send_packet(s->dec_ctx, NULL);
                while (avcodec_receive_frame(s->dec_ctx, s->dec_frame) == 0) {
                    double pts = frame_pts_seconds(s, s->dec_frame, target_sec);
                    av_frame_unref(s->best_frame);
                    av_frame_move_ref(s->best_frame, s->dec_frame);
                    best_pts = pts;
                    have_best = 1;
                    if (pts >= target_sec - 0.015) {
                        break;
                    }
                }
                break;
            }
            if (s->pkt->stream_index != s->video_stream_idx) {
                av_packet_unref(s->pkt);
                continue;
            }
            int send_ret = avcodec_send_packet(s->dec_ctx, s->pkt);
            av_packet_unref(s->pkt);
            if (send_ret < 0 && send_ret != AVERROR(EAGAIN)) {
                continue;
            }
            while (avcodec_receive_frame(s->dec_ctx, s->dec_frame) == 0) {
                double pts = frame_pts_seconds(s, s->dec_frame, target_sec);
                av_frame_unref(s->best_frame);
                av_frame_move_ref(s->best_frame, s->dec_frame);
                best_pts = pts;
                have_best = 1;
                decoded++;
                if (pts >= target_sec - 0.015) {
                    done = 1;
                    break;
                }
            }
        }

        if (!have_best) {
            s->has_last_pts = 0;
            return -1;
        }
        s->has_last_pts = 1;
        s->last_decoded_pts = best_pts;
        s->last_was_fast = 0;
    }

    int enc_res = encode_frame_jpeg(s, s->best_frame, out_data, out_size);
    av_frame_unref(s->best_frame);
    if (enc_res < 0) {
        return -1;
    }
    *out_pts = best_pts;
    return 0;
}

void scrubber_free_buf(uint8_t *buf) {
    free(buf);
}

void scrubber_close(FFmpegScrubber *s) {
    if (!s) {
        return;
    }
    free_va_encoder(s);
    if (s->sw_jpg_enc) {
        avcodec_free_context(&s->sw_jpg_enc);
    }
    if (s->sws_ctx) {
        sws_freeContext(s->sws_ctx);
    }
    if (s->yuv_frame) {
        av_frame_free(&s->yuv_frame);
    }
    if (s->sw_frame) {
        av_frame_free(&s->sw_frame);
    }
    if (s->filt_frame) {
        av_frame_free(&s->filt_frame);
    }
    if (s->best_frame) {
        av_frame_free(&s->best_frame);
    }
    if (s->dec_frame) {
        av_frame_free(&s->dec_frame);
    }
    if (s->enc_pkt) {
        av_packet_free(&s->enc_pkt);
    }
    if (s->pkt) {
        av_packet_free(&s->pkt);
    }
    if (s->dec_ctx) {
        avcodec_free_context(&s->dec_ctx);
    }
    if (s->hw_device_ctx) {
        av_buffer_unref(&s->hw_device_ctx);
    }
    if (s->fmt_ctx) {
        avformat_close_input(&s->fmt_ctx);
    }
    free(s);
}
