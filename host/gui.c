#include "gui.h"

#include <X11/Xlib.h>
#include <X11/Xutil.h>
#include <X11/extensions/XTest.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include <turbojpeg.h>

static uint64_t now_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (uint64_t)ts.tv_sec * 1000u + (uint64_t)ts.tv_nsec / 1000000u;
}

static int handle_x_error(Display *display, XErrorEvent *event) {
    if (event->error_code == BadAtom && event->request_code == 20) return 0;
    char text[256];
    XGetErrorText(display, event->error_code, text, sizeof(text));
    fprintf(stderr, "x error: %s request=%d minor=%d\n", text, event->request_code, event->minor_code);
    return 0;
}

static void set_error(char *error, size_t error_size, const char *message) {
    if (error && error_size > 0) snprintf(error, error_size, "%s", message);
}

static Window map_children(Display *display, Window window) {
    Window root = 0;
    Window parent = 0;
    Window *children = NULL;
    unsigned int count = 0;
    Window first = 0;
    if (!XQueryTree(display, window, &root, &parent, &children, &count)) return 0;
    for (unsigned int index = 0; index < count; index++) {
        XMapWindow(display, children[index]);
        if (first == 0) first = children[index];
    }
    if (children) XFree(children);
    XSync(display, False);
    return first;
}

#define XEMBED_EMBEDDED_NOTIFY 0
#define XEMBED_WINDOW_ACTIVATE 1
#define XEMBED_REQUEST_FOCUS 3
#define XEMBED_FOCUS_IN 4

static void send_xembed_message(Display *display, Window window, Atom type, long message, long detail,
                                long data1, long data2) {
    XEvent event;
    memset(&event, 0, sizeof(event));
    event.xclient.type = ClientMessage;
    event.xclient.window = window;
    event.xclient.message_type = type;
    event.xclient.format = 32;
    event.xclient.data.l[0] = CurrentTime;
    event.xclient.data.l[1] = message;
    event.xclient.data.l[2] = detail;
    event.xclient.data.l[3] = data1;
    event.xclient.data.l[4] = data2;
    XSendEvent(display, window, False, NoEventMask, &event);
    XSync(display, False);
}

static void pump_events(gui_state_t *state) {
    Display *display = state->display;
    if (!display) return;

    while (XPending(display) > 0) {
        XEvent event;
        XNextEvent(display, &event);
        if ((event.type == CreateNotify && event.xcreatewindow.parent == state->window) ||
            (event.type == ReparentNotify && event.xreparent.parent == state->window)) {
            Window child = event.type == CreateNotify ? event.xcreatewindow.window : event.xreparent.window;
            if (child == state->xembed_child && event.type == CreateNotify) continue;
            state->xembed_child = child;

            uint32_t version = 0;
            bool has_xembed = false;
            Atom actual_type = None;
            int actual_format = 0;
            unsigned long count = 0;
            unsigned long after = 0;
            unsigned char *data = NULL;
            if (state->xembed_info_atom != None &&
                XGetWindowProperty(display, child, state->xembed_info_atom, 0, 2, False,
                                   state->xembed_info_atom, &actual_type, &actual_format, &count, &after,
                                   &data) == Success &&
                data) {
                if (actual_format == 32 && count >= 2) {
                    uint32_t *values = (uint32_t *)data;
                    version = values[0];
                    has_xembed = true;
                }
                XFree(data);
            }
            state->xembed_version = version;

            if (has_xembed && state->xembed_atom != None) {
                send_xembed_message(display, child, state->xembed_atom, XEMBED_EMBEDDED_NOTIFY, 0,
                                    (long)state->window, (long)version);
            }
            XMapWindow(display, child);
            if (has_xembed) {
                XResizeWindow(display, child, state->width, state->height);
                if (state->xembed_atom != None) {
                    send_xembed_message(display, child, state->xembed_atom, XEMBED_WINDOW_ACTIVATE, 0,
                                        (long)state->window, (long)version);
                    send_xembed_message(display, child, state->xembed_atom, XEMBED_FOCUS_IN, 0,
                                        (long)state->window, (long)version);
                }
            }
            XSetInputFocus(display, child, RevertToParent, CurrentTime);
            XSync(display, False);
        } else if (event.type == ClientMessage && state->xembed_child != 0 &&
                   event.xclient.message_type == state->xembed_atom &&
                   event.xclient.data.l[1] == XEMBED_REQUEST_FOCUS) {
            send_xembed_message(display, state->xembed_child, state->xembed_atom, XEMBED_FOCUS_IN, 0,
                                (long)state->window, (long)state->xembed_version);
            XSetInputFocus(display, state->xembed_child, RevertToParent, CurrentTime);
            XFlush(display);
        }
    }
}

static uint64_t hash_bytes(const uint8_t *data, size_t length) {
    uint64_t hash = 1469598103934665603ULL;
    for (size_t i = 0; i < length; i += 16) {
        hash ^= data[i];
        hash *= 1099511628211ULL;
    }
    return hash;
}

bool gui_window_create(gui_state_t *state, uint32_t width, uint32_t height, char *error, size_t error_size) {
    memset(state, 0, sizeof(*state));
    XSetErrorHandler(handle_x_error);

    Display *display = XOpenDisplay(NULL);
    if (!display) {
        set_error(error, error_size, "cannot open x display");
        return false;
    }

    int screen = DefaultScreen(display);
    uint32_t screen_width = (uint32_t)DisplayWidth(display, screen);
    uint32_t screen_height = (uint32_t)DisplayHeight(display, screen);
    if (width == 0 || width > screen_width) width = screen_width;
    if (height == 0 || height > screen_height) height = screen_height;

    Window window = XCreateSimpleWindow(display, RootWindow(display, screen), 0, 0, width, height, 0, 0, 0);
    if (!window) {
        XCloseDisplay(display);
        set_error(error, error_size, "cannot create x window");
        return false;
    }

    XStoreName(display, window, "plugin");
    XSelectInput(display, window, SubstructureNotifyMask | PropertyChangeMask | FocusChangeMask);
    Atom xembed_atom = XInternAtom(display, "_XEMBED", False);
    Atom xembed_info_atom = XInternAtom(display, "_XEMBED_INFO", False);
    XMapWindow(display, window);
    XSync(display, False);

    void *compressor = tjInitCompress();
    if (!compressor) {
        XDestroyWindow(display, window);
        XCloseDisplay(display);
        set_error(error, error_size, "cannot init jpeg compressor");
        return false;
    }

    uint8_t *rgb = malloc((size_t)width * height * 3);
    if (!rgb) {
        tjDestroy((tjhandle)compressor);
        XDestroyWindow(display, window);
        XCloseDisplay(display);
        set_error(error, error_size, "cannot allocate frame buffer");
        return false;
    }

    state->display = display;
    state->window = window;
    state->root = RootWindow(display, screen);
    state->width = width;
    state->height = height;
    state->open = 1;
    state->rgb = rgb;
    state->compressor = compressor;
    state->xembed_atom = xembed_atom;
    state->xembed_info_atom = xembed_info_atom;
    return true;
}

void gui_window_destroy(gui_state_t *state) {
    if (!state->display) return;

    Display *display = state->display;
    if (state->window) XDestroyWindow(display, state->window);
    XCloseDisplay(display);
    if (state->compressor) tjDestroy((tjhandle)state->compressor);
    if (state->jpeg) tjFree(state->jpeg);
    free(state->rgb);

    memset(state, 0, sizeof(*state));
}

bool gui_set_bounds(gui_state_t *state, uint32_t width, uint32_t height) {
    if (!state->display) return false;

    Display *display = state->display;
    int screen = DefaultScreen(display);
    uint32_t screen_width = (uint32_t)DisplayWidth(display, screen);
    uint32_t screen_height = (uint32_t)DisplayHeight(display, screen);
    if (width == 0 || width > screen_width) width = screen_width;
    if (height == 0 || height > screen_height) height = screen_height;

    uint8_t *rgb = malloc((size_t)width * height * 3);
    if (!rgb) return false;

    XResizeWindow(display, state->window, width, height);
    // CLAP request_resize and VST3 resizeView arrive after the child window is
    // mapped; pump_events only sizes it on Create/Reparent, so follow the
    // parent here or the plugin keeps rendering at its initial size.
    if (state->xembed_child) XResizeWindow(display, state->xembed_child, width, height);
    XSync(display, False);

    free(state->rgb);
    state->rgb = rgb;
    state->width = width;
    state->height = height;
    state->last_hash = 0;
    return true;
}

void gui_map_and_focus(gui_state_t *state) {
    if (!state->display) return;

    pump_events(state);
    Display *display = state->display;
    Window child = map_children(display, state->window);
    XSetInputFocus(display, child ? child : state->window, RevertToParent, CurrentTime);
    XSync(display, False);
}

void gui_force_frame(gui_state_t *state) {
    if (!state || !state->open) return;
    state->force_frame = true;
}

bool gui_frame(gui_state_t *state, uint8_t **jpeg, unsigned long *size, uint16_t *width, uint16_t *height, uint32_t *sequence) {
    if (!state->open) return false;
    pump_events(state);


    uint64_t now = now_ms();
    if (now - state->last_frame_ms < 33) return false;
    state->last_frame_ms = now;

    Display *display = state->display;
    XImage *image = XGetImage(display, state->root, 0, 0, state->width, state->height, AllPlanes, ZPixmap);
    if (!image) return false;

    size_t pixels = (size_t)state->width * state->height;
    uint8_t *source = state->rgb;
    int red_shift = 0;
    int green_shift = 0;
    int blue_shift = 0;
    for (unsigned long mask = image->red_mask; mask && !(mask & 1); mask >>= 1) red_shift++;
    for (unsigned long mask = image->green_mask; mask && !(mask & 1); mask >>= 1) green_shift++;
    for (unsigned long mask = image->blue_mask; mask && !(mask & 1); mask >>= 1) blue_shift++;

    if (image->bits_per_pixel == 32) {
        for (uint32_t y = 0; y < state->height; y++) {
            uint32_t *row = (uint32_t *)(image->data + (size_t)y * image->bytes_per_line);
            uint8_t *out = source + (size_t)y * state->width * 3;
            for (uint32_t x = 0; x < state->width; x++) {
                uint32_t pixel = row[x];
                out[0] = (uint8_t)((pixel & image->red_mask) >> red_shift);
                out[1] = (uint8_t)((pixel & image->green_mask) >> green_shift);
                out[2] = (uint8_t)((pixel & image->blue_mask) >> blue_shift);
                out += 3;
            }
        }
    } else {
        for (uint32_t y = 0; y < state->height; y++) {
            uint8_t *out = source + (size_t)y * state->width * 3;
            for (uint32_t x = 0; x < state->width; x++) {
                unsigned long pixel = XGetPixel(image, (int)x, (int)y);
                out[0] = (uint8_t)((pixel & image->red_mask) >> red_shift);
                out[1] = (uint8_t)((pixel & image->green_mask) >> green_shift);
                out[2] = (uint8_t)((pixel & image->blue_mask) >> blue_shift);
                out += 3;
            }
        }
    }

    uint64_t hash = hash_bytes(source, pixels * 3);
    int unchanged = hash == state->last_hash;
    state->last_hash = hash;
    XDestroyImage(image);
    if (unchanged && !state->force_frame) return false;

    unsigned char *buffer = (unsigned char *)state->jpeg;
    unsigned long buffer_size = state->jpeg_size;
    int result = tjCompress2((tjhandle)state->compressor, source, (int)state->width, (int)state->width * 3,
                             (int)state->height, TJPF_RGB, &buffer, &buffer_size, TJSAMP_420, 70,
                             TJFLAG_FASTDCT);
    if (result != 0) return false;
    state->force_frame = false;

    state->jpeg = (uint8_t *)buffer;
    state->jpeg_size = buffer_size;

    *jpeg = state->jpeg;
    *size = state->jpeg_size;
    *width = (uint16_t)state->width;
    *height = (uint16_t)state->height;
    *sequence = ++state->sequence;
    return true;
}

bool gui_pointer(gui_state_t *state, int x, int y, int button, int down) {
    if (!state->open) return false;
    Display *display = state->display;
    XTestFakeMotionEvent(display, -1, x, y, CurrentTime);
    if (button >= 0) XTestFakeButtonEvent(display, button + 1, down ? True : False, CurrentTime);
    XFlush(display);
    return true;
}

bool gui_scroll(gui_state_t *state, int x, int y, int delta) {
    if (!state->open) return false;
    Display *display = state->display;
    int button = delta < 0 ? 4 : 5;
    XTestFakeMotionEvent(display, -1, x, y, CurrentTime);
    XTestFakeButtonEvent(display, button, True, CurrentTime);
    XTestFakeButtonEvent(display, button, False, CurrentTime);
    XFlush(display);
    return true;
}

bool gui_key(gui_state_t *state, uint32_t keysym, int down) {
    if (!state->open) return false;
    Display *display = state->display;
    KeyCode code = XKeysymToKeycode(display, (KeySym)keysym);
    if (!code) return false;
    XTestFakeKeyEvent(display, code, down ? True : False, CurrentTime);
    XFlush(display);
    return true;
}
