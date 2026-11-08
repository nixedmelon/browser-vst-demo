#include "wav.h"

#include <string.h>

static void put_u16(uint8_t *data, uint16_t value) {
    data[0] = (uint8_t)value;
    data[1] = (uint8_t)(value >> 8);
}

static void put_u32(uint8_t *data, uint32_t value) {
    data[0] = (uint8_t)value;
    data[1] = (uint8_t)(value >> 8);
    data[2] = (uint8_t)(value >> 16);
    data[3] = (uint8_t)(value >> 24);
}

bool wav_open(wav_writer_t *writer, const char *path, uint32_t sample_rate, uint16_t channels) {
    FILE *file = fopen(path, "wb");
    if (!file) return false;

    uint8_t header[44] = {0};
    memcpy(header, "RIFF", 4);
    put_u32(header + 4, 36);
    memcpy(header + 8, "WAVE", 4);
    memcpy(header + 12, "fmt ", 4);
    put_u32(header + 16, 16);
    put_u16(header + 20, 1);
    put_u16(header + 22, channels);
    put_u32(header + 24, sample_rate);
    put_u32(header + 28, sample_rate * channels * 2);
    put_u16(header + 32, (uint16_t)(channels * 2));
    put_u16(header + 34, 16);
    memcpy(header + 36, "data", 4);
    put_u32(header + 40, 0);

    if (fwrite(header, 1, sizeof(header), file) != sizeof(header)) {
        fclose(file);
        return false;
    }

    writer->file = file;
    writer->data_bytes = 0;
    return true;
}

void wav_write(wav_writer_t *writer, const int16_t *samples, size_t count) {
    if (!writer->file || count == 0) return;
    fwrite(samples, sizeof(int16_t), count, writer->file);
    writer->data_bytes += (uint32_t)(count * sizeof(int16_t));
}

void wav_close(wav_writer_t *writer) {
    if (!writer->file) return;

    uint8_t value[4];
    put_u32(value, writer->data_bytes + 36);
    fseek(writer->file, 4, SEEK_SET);
    fwrite(value, 1, 4, writer->file);

    put_u32(value, writer->data_bytes);
    fseek(writer->file, 40, SEEK_SET);
    fwrite(value, 1, 4, writer->file);

    fclose(writer->file);
    writer->file = NULL;
}
