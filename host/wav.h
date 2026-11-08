#ifndef VST_DEMO_WAV_H
#define VST_DEMO_WAV_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <stdio.h>

typedef struct wav_writer {
    FILE *file;
    uint32_t data_bytes;
} wav_writer_t;

bool wav_open(wav_writer_t *writer, const char *path, uint32_t sample_rate, uint16_t channels);
void wav_write(wav_writer_t *writer, const int16_t *samples, size_t count);
void wav_close(wav_writer_t *writer);

#endif
