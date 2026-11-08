#include "proto.h"

#include <arpa/inet.h>
#include <errno.h>
#include <string.h>
#include <unistd.h>

static bool write_all(int fd, const uint8_t *data, size_t length) {
    size_t offset = 0;
    while (offset < length) {
        ssize_t written = write(fd, data + offset, length - offset);
        if (written < 0) {
            if (errno == EINTR) continue;
            return false;
        }
        if (written == 0) return false;
        offset += (size_t)written;
    }
    return true;
}

static bool read_all(int fd, uint8_t *data, size_t length) {
    size_t offset = 0;
    while (offset < length) {
        ssize_t received = read(fd, data + offset, length - offset);
        if (received < 0) {
            if (errno == EINTR) continue;
            return false;
        }
        if (received == 0) return false;
        offset += (size_t)received;
    }
    return true;
}

bool proto_write_frame(int fd, uint8_t type, const void *payload, uint32_t length) {
    if (length > (1u << 24)) return false;
    uint32_t total = htonl(length + 1);
    uint8_t header[5];
    memcpy(header, &total, 4);
    header[4] = type;
    if (!write_all(fd, header, sizeof(header))) return false;
    if (length > 0 && !write_all(fd, payload, length)) return false;
    return true;
}

bool proto_read_frame(int fd, uint8_t *buffer, uint32_t capacity, uint8_t *type, uint8_t **payload, uint32_t *length) {
    uint8_t header[4];
    if (!read_all(fd, header, sizeof(header))) return false;
    uint32_t network;
    memcpy(&network, header, sizeof(network));
    uint32_t total = ntohl(network);
    if (total < 1 || total > capacity) return false;
    if (!read_all(fd, buffer, total)) return false;
    *type = buffer[0];
    *payload = buffer + 1;
    *length = total - 1;
    return true;
}

bool proto_parse_frame(const uint8_t *data, size_t available, uint8_t *type, const uint8_t **payload, uint32_t *length,
                       size_t *consumed) {
    if (available < 5) return false;
    uint32_t network;
    memcpy(&network, data, sizeof(network));
    uint32_t total = ntohl(network);
    if (total < 1) return false;
    if (available < 4 + (size_t)total) return false;
    *type = data[4];
    *payload = data + 5;
    *length = total - 1;
    *consumed = 4 + (size_t)total;
    return true;
}

bool proto_write_message(int fd, uint8_t type, const ProtobufCMessage *message, uint8_t *buffer, size_t capacity) {
    size_t size = protobuf_c_message_get_packed_size(message);
    if (size > capacity || size > (1u << 24)) return false;
    protobuf_c_message_pack(message, buffer);
    return proto_write_frame(fd, type, buffer, (uint32_t)size);
}
