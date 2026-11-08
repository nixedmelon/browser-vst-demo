#ifndef VST_DEMO_PROTO_H
#define VST_DEMO_PROTO_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>
#include <protobuf-c/protobuf-c.h>

#define PROTO_FRAME_BLOCK 1
#define PROTO_FRAME_COMMAND 2
#define PROTO_FRAME_EVENT 3
#define PROTO_FRAME_AUDIO 4

bool proto_write_frame(int fd, uint8_t type, const void *payload, uint32_t length);
bool proto_read_frame(int fd, uint8_t *buffer, uint32_t capacity, uint8_t *type, uint8_t **payload, uint32_t *length);
bool proto_parse_frame(const uint8_t *data, size_t available, uint8_t *type, const uint8_t **payload, uint32_t *length,
                       size_t *consumed);
bool proto_write_message(int fd, uint8_t type, const ProtobufCMessage *message, uint8_t *buffer, size_t capacity);

#endif
