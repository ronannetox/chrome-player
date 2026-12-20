#ifndef FFMPEG_SCRUBBER_H
#define FFMPEG_SCRUBBER_H

#include <stddef.h>
#include <stdint.h>

typedef struct FFmpegScrubber FFmpegScrubber;

// Open a persistent scrubber for media_path (0-based video stream index).
// vaapi_device may be NULL or "" to disable VAAPI hardware acceleration.
// max_width caps output width while preserving aspect ratio (e.g. 1920).
FFmpegScrubber *scrubber_open(const char *media_path, int video_idx, const char *vaapi_device, int max_width);

// Extract a single JPEG frame at target_sec.
// fast_mode != 0 seeks to and decodes only a single keyframe (fastest).
// fast_mode == 0 decodes accurately to target_sec (reusing open decoder for sequential forward steps).
// On success, returns 0, allocates *out_data (caller must free via scrubber_free_buf), sets *out_size and *out_pts.
int scrubber_extract_frame(FFmpegScrubber *s, double target_sec, int fast_mode,
                           uint8_t **out_data, size_t *out_size, double *out_pts);

void scrubber_free_buf(uint8_t *buf);
void scrubber_close(FFmpegScrubber *s);

#endif
