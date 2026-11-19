#ifndef VST_DEMO_GUI_H
#define VST_DEMO_GUI_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef struct gui_state {
    void *display;
    unsigned long window;
    unsigned long root;
    uint32_t width;
    uint32_t height;
    uint32_t sequence;
    int open;
    uint8_t *rgb;
    uint8_t *jpeg;
    unsigned long jpeg_size;
    uint64_t last_hash;
    uint64_t last_frame_ms;
    bool force_frame;
    void *compressor;
    unsigned long xembed_atom;
    unsigned long xembed_info_atom;
    unsigned long xembed_child;
    uint32_t xembed_version;
} gui_state_t;

bool gui_window_create(gui_state_t *state, uint32_t width, uint32_t height, char *error, size_t error_size);
void gui_window_destroy(gui_state_t *state);
bool gui_set_bounds(gui_state_t *state, uint32_t width, uint32_t height);
void gui_map_and_focus(gui_state_t *state);
void gui_force_frame(gui_state_t *state);
bool gui_frame(gui_state_t *state, uint8_t **jpeg, unsigned long *size, uint16_t *width, uint16_t *height, uint32_t *sequence);
bool gui_pointer(gui_state_t *state, int x, int y, int button, int down);
bool gui_scroll(gui_state_t *state, int x, int y, int delta);
bool gui_key(gui_state_t *state, uint32_t keysym, int down);

#endif
