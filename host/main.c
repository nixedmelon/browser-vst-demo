#include "format.h"
#include "gui.h"
#include "host.pb-c.h"
#include "proto.h"
#include "wav.h"

#include <X11/Xlib.h>
#include <poll.h>
#include <pthread.h>
#include <signal.h>
#include <stdbool.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <sys/un.h>
#include <unistd.h>

static volatile sig_atomic_t g_running = 1;
static uint8_t send_buffer[512 * 1024];

typedef struct audio_thread_state {
    plugin_instance_t *instance;
    const plugin_format_t *format;
    int listen_fd;
    int conn_fd;
    volatile bool stop;
    volatile bool failed;
    volatile bool started;
    char error[512];
    pthread_mutex_t mutex;
    pthread_cond_t condition;
    uint8_t arena[64 * 1024];
    size_t arena_used;
} audio_thread_state_t;

static void handle_signal(int signal_number) {
    (void)signal_number;
    g_running = 0;
}

static void *arena_alloc(void *data, size_t size) {
    audio_thread_state_t *state = data;
    size_t aligned = (size + 7u) & ~(size_t)7u;
    if (state->arena_used + aligned > sizeof(state->arena)) return NULL;
    void *pointer = state->arena + state->arena_used;
    state->arena_used += aligned;
    return pointer;
}

static void arena_free(void *data, void *pointer) {
    (void)data;
    (void)pointer;
}

static bool send_event(int fd, Host__Event *event) {
    return proto_write_message(fd, PROTO_FRAME_EVENT, &event->base, send_buffer, sizeof(send_buffer));
}

static bool send_error(int fd, const char *message) {
    Host__Event event = HOST__EVENT__INIT;
    Host__Error error = HOST__ERROR__INIT;
    error.message = (char *)message;
    event.event_case = HOST__EVENT__EVENT_ERROR;
    event.error = &error;
    return send_event(fd, &event);
}

static bool send_ready(int fd) {
    Host__Event event = HOST__EVENT__INIT;
    Host__Ready ready = HOST__READY__INIT;
    ready.protocol_version = 1;
    event.event_case = HOST__EVENT__EVENT_READY;
    event.ready = &ready;
    return send_event(fd, &event);
}

static bool send_state_saved(int fd, const uint8_t *data, size_t size) {
    Host__Event event = HOST__EVENT__INIT;
    Host__StateSaved saved = HOST__STATE_SAVED__INIT;
    saved.data.data = (uint8_t *)data;
    saved.data.len = size;
    event.event_case = HOST__EVENT__EVENT_STATE_SAVED;
    event.state_saved = &saved;

    size_t packed = host__event__get_packed_size(&event);
    if (packed > (1u << 24)) return false;
    uint8_t *buffer = malloc(packed);
    if (!buffer) return false;
    host__event__pack(&event, buffer);
    bool sent = proto_write_frame(fd, PROTO_FRAME_EVENT, buffer, (uint32_t)packed);
    free(buffer);
    return sent;
}

static bool send_state_loaded(int fd, bool ok, const char *message) {
    Host__Event event = HOST__EVENT__INIT;
    Host__StateLoaded loaded = HOST__STATE_LOADED__INIT;
    loaded.ok = ok;
    loaded.error = (char *)(message ? message : "");
    event.event_case = HOST__EVENT__EVENT_STATE_LOADED;
    event.state_loaded = &loaded;
    return send_event(fd, &event);
}

static bool send_parameters(int fd, plugin_instance_t *instance, const plugin_format_t *format) {
    Host__Event event = HOST__EVENT__INIT;
    Host__ParameterList list = HOST__PARAMETER_LIST__INIT;
    event.event_case = HOST__EVENT__EVENT_PARAMETERS;
    event.parameters = &list;

    if (!format->param_count || !format->param_info) return send_event(fd, &event);

    uint32_t count = format->param_count(instance);
    if (count == 0) return send_event(fd, &event);

    plugin_param_info_t *params = calloc(count, sizeof(*params));
    Host__ParameterInfo *infos = calloc(count, sizeof(*infos));
    Host__ParameterInfo **items = calloc(count, sizeof(*items));
    if (!params || !infos || !items) {
        free(params);
        free(infos);
        free(items);
        return false;
    }

    size_t used = 0;
    for (uint32_t index = 0; index < count; index++) {
        if (!format->param_info(instance, index, &params[used])) continue;
        Host__ParameterInfo *item = &infos[used];
        host__parameter_info__init(item);
        item->id = params[used].id;
        item->name = params[used].name;
        item->module = params[used].module;
        item->flags = params[used].flags;
        item->step_count = params[used].step_count;
        item->min_value = params[used].min_value;
        item->max_value = params[used].max_value;
        item->default_value = params[used].default_value;
        item->value = params[used].value;
        item->text = params[used].text;
        items[used] = item;
        used++;
    }

    list.n_parameters = used;
    list.parameters = items;
    bool sent = send_event(fd, &event);
    free(items);
    free(infos);
    free(params);
    return sent;
}

static bool send_editor_state(int fd, bool open, uint32_t width, uint32_t height) {
    Host__Event event = HOST__EVENT__INIT;
    Host__EditorState editor = HOST__EDITOR_STATE__INIT;
    editor.open = open;
    editor.width = width;
    editor.height = height;
    event.event_case = HOST__EVENT__EVENT_EDITOR;
    event.editor = &editor;
    return send_event(fd, &event);
}

static bool send_video(int fd, uint8_t *jpeg, unsigned long jpeg_size, uint16_t width, uint16_t height,
                       uint32_t sequence) {
    Host__Event event = HOST__EVENT__INIT;
    Host__VideoFrame video = HOST__VIDEO_FRAME__INIT;
    video.width = width;
    video.height = height;
    video.sequence = sequence;
    video.jpeg.data = jpeg;
    video.jpeg.len = jpeg_size;
    event.event_case = HOST__EVENT__EVENT_VIDEO;
    event.video = &video;
    return send_event(fd, &event);
}

static int listen_unix(const char *path) {
    int fd = socket(AF_UNIX, SOCK_STREAM, 0);
    if (fd < 0) return -1;

    struct sockaddr_un address;
    memset(&address, 0, sizeof(address));
    address.sun_family = AF_UNIX;
    if (strlen(path) >= sizeof(address.sun_path)) {
        close(fd);
        return -1;
    }
    snprintf(address.sun_path, sizeof(address.sun_path), "%s", path);

    unlink(path);
    if (bind(fd, (struct sockaddr *)&address, sizeof(address)) < 0) {
        close(fd);
        return -1;
    }
    chmod(path, 0777);
    if (listen(fd, 1) < 0) {
        close(fd);
        return -1;
    }
    return fd;
}

static void close_sockets(int control_fd, int control_listen, int audio_listen, const char *control_path,
                          const char *audio_path) {
    if (control_fd >= 0) close(control_fd);
    if (control_listen >= 0) close(control_listen);
    if (audio_listen >= 0) close(audio_listen);
    unlink(control_path);
    unlink(audio_path);
}

static int render_wav(const char *output_path, const plugin_format_t *format, const char *plugin_path,
                      const char *plugin_id, double seconds, int note) {
    char error[512] = {0};

    plugin_instance_t *instance = format->load(plugin_path, plugin_id, error, sizeof(error));
    if (!instance) {
        fprintf(stderr, "load failed: %s\n", error);
        return 1;
    }
    if (!format->activate(instance, 48000.0, VST_DEMO_MAX_FRAMES, error, sizeof(error))) {
        fprintf(stderr, "activate failed: %s\n", error);
        format->destroy(instance);
        return 1;
    }
    if (!format->start(instance, error, sizeof(error))) {
        fprintf(stderr, "start failed: %s\n", error);
        format->deactivate(instance);
        format->destroy(instance);
        return 1;
    }

    wav_writer_t writer;
    if (!wav_open(&writer, output_path, 48000, 2)) {
        fprintf(stderr, "cannot open %s\n", output_path);
        format->stop(instance);
        format->deactivate(instance);
        format->destroy(instance);
        return 1;
    }

    uint32_t total_frames = (uint32_t)(seconds * 48000.0);
    uint32_t release_frame = total_frames > 24000 ? total_frames - 24000 : total_frames / 2;
    float *input = calloc(VST_DEMO_BLOCK_FRAMES * 2, sizeof(float));
    float *output = calloc(VST_DEMO_BLOCK_FRAMES * 2, sizeof(float));
    int16_t *pcm = calloc(VST_DEMO_BLOCK_FRAMES * 2, sizeof(int16_t));
    bool released = false;

    format->note_on(instance, (int16_t)note, 0.8);
    for (uint32_t frame = 0; frame < total_frames; frame += VST_DEMO_BLOCK_FRAMES) {
        uint32_t frames = total_frames - frame;
        if (frames > VST_DEMO_BLOCK_FRAMES) frames = VST_DEMO_BLOCK_FRAMES;
        if (!released && frame >= release_frame) {
            format->note_off(instance, (int16_t)note);
            released = true;
        }
        if (!format->process(instance, input, output, frames, error, sizeof(error))) {
            fprintf(stderr, "process failed: %s\n", error);
            break;
        }
        for (uint32_t index = 0; index < frames * 2; index++) {
            float value = output[index];
            if (value > 1.0f) value = 1.0f;
            if (value < -1.0f) value = -1.0f;
            pcm[index] = (int16_t)(value * 32767.0f);
        }
        wav_write(&writer, pcm, frames * 2);
    }

    free(input);
    free(output);
    free(pcm);
    wav_close(&writer);
    format->stop(instance);
    format->deactivate(instance);
    format->destroy(instance);
    return 0;
}

static void audio_signal_start(audio_thread_state_t *state, bool failed, const char *message) {
    pthread_mutex_lock(&state->mutex);
    if (failed) {
        snprintf(state->error, sizeof(state->error), "%s", message ? message : "audio start failed");
        state->failed = true;
    } else {
        state->started = true;
    }
    pthread_cond_signal(&state->condition);
    pthread_mutex_unlock(&state->mutex);
}

static void *audio_thread_main(void *argument) {
    audio_thread_state_t *state = argument;
    state->conn_fd = accept(state->listen_fd, NULL, NULL);
    if (state->conn_fd < 0) {
        audio_signal_start(state, true, "accept failed");
        return NULL;
    }

    char error[512] = {0};
    if (!state->format->start(state->instance, error, sizeof(error))) {
        audio_signal_start(state, true, error);
        return NULL;
    }
    audio_signal_start(state, false, NULL);

    uint8_t frame_buffer[64 * 1024];
    float output[VST_DEMO_MAX_FRAMES * 2];

    while (!state->stop) {
        uint8_t type = 0;
        uint8_t *payload = NULL;
        uint32_t length = 0;
        if (!proto_read_frame(state->conn_fd, frame_buffer, sizeof(frame_buffer), &type, &payload, &length)) break;
        if (type != PROTO_FRAME_BLOCK) continue;

        state->arena_used = 0;
        ProtobufCAllocator allocator = {.alloc = arena_alloc, .free = arena_free, .allocator_data = state};
        Host__Block *block = host__block__unpack(&allocator, length, payload);
        if (!block) {
            snprintf(state->error, sizeof(state->error), "invalid audio block");
            state->failed = true;
            state->stop = true;
            break;
        }

        uint32_t frames = block->frames;
        if (frames == 0 || frames > VST_DEMO_MAX_FRAMES || block->channels != 2 ||
            block->n_input != (size_t)frames * 2) {
            snprintf(state->error, sizeof(state->error), "invalid audio block layout");
            state->failed = true;
            state->stop = true;
            break;
        }

        for (size_t index = 0; index < block->n_events; index++) {
            Host__AudioEvent *event = block->events[index];
            switch (event->event_case) {
            case HOST__AUDIO_EVENT__EVENT_NOTE_ON:
                state->format->note_on(state->instance, (int16_t)event->note_on->key, event->note_on->velocity);
                break;
            case HOST__AUDIO_EVENT__EVENT_NOTE_OFF:
                state->format->note_off(state->instance, (int16_t)event->note_off->key);
                break;
            case HOST__AUDIO_EVENT__EVENT_PARAM_VALUE:
                state->format->set_param(state->instance, event->param_value->id, event->param_value->value);
                break;
            default:
                break;
            }
        }

        if (!state->format->process(state->instance, block->input, output, frames, error, sizeof(error))) {
            snprintf(state->error, sizeof(state->error), "%s", error);
            state->failed = true;
            state->stop = true;
            break;
        }

        Host__AudioChunk chunk = HOST__AUDIO_CHUNK__INIT;
        chunk.frames = frames;
        chunk.channels = 2;
        chunk.n_samples = (size_t)frames * 2;
        chunk.samples = output;
        if (!proto_write_message(state->conn_fd, PROTO_FRAME_AUDIO, &chunk.base, frame_buffer, sizeof(frame_buffer))) {
            state->stop = true;
            break;
        }
    }

    state->format->stop(state->instance);
    return NULL;
}

static void handle_command_batch(Host__CommandBatch *batch, plugin_instance_t *instance, const plugin_format_t *format,
                                 gui_state_t *gui, int control_fd, bool *gui_open) {
    for (size_t index = 0; index < batch->n_commands; index++) {
        Host__ControlCommand *command = batch->commands[index];
        switch (command->command_case) {
        case HOST__CONTROL_COMMAND__COMMAND_EDITOR:
            if (command->editor->open) {
                if (*gui_open) break;
                char error[512] = {0};
                if (!gui_window_create(gui, 800, 600, error, sizeof(error))) {
                    send_error(control_fd, error);
                    break;
                }
                uint32_t width = 0;
                uint32_t height = 0;
                if (!format->gui_create(instance, gui->window, &width, &height, error, sizeof(error))) {
                    gui_window_destroy(gui);
                    send_error(control_fd, error);
                    break;
                }
                if (!gui_set_bounds(gui, width, height)) {
                    format->gui_destroy(instance);
                    gui_window_destroy(gui);
                    send_error(control_fd, "cannot size editor");
                    break;
                }
                gui_map_and_focus(gui);
                *gui_open = true;
                send_editor_state(control_fd, true, gui->width, gui->height);
            } else {
                if (!*gui_open) break;
                format->gui_destroy(instance);
                gui_window_destroy(gui);
                *gui_open = false;
                send_editor_state(control_fd, false, 0, 0);
            }
            break;
        case HOST__CONTROL_COMMAND__COMMAND_POINTER: {
            Host__PointerCommand *pointer = command->pointer;
            int down = pointer->kind == HOST__POINTER_KIND__POINTER_DOWN;
            int button = pointer->kind == HOST__POINTER_KIND__POINTER_MOVE ? -1 : pointer->button;
            gui_pointer(gui, pointer->x, pointer->y, button, down);
            if (format->request_redraw && button >= 0) format->request_redraw(instance);
            break;
        }
        case HOST__CONTROL_COMMAND__COMMAND_SCROLL:
            gui_scroll(gui, command->scroll->x, command->scroll->y, command->scroll->delta);
            break;
        case HOST__CONTROL_COMMAND__COMMAND_KEY:
            gui_key(gui, command->key->keysym, command->key->down);
            break;
        case HOST__CONTROL_COMMAND__COMMAND_REPAINT:
            if (*gui_open && format->request_redraw) format->request_redraw(instance);
            gui_force_frame(gui);
            break;
        case HOST__CONTROL_COMMAND__COMMAND_QUIT:
            g_running = 0;
            break;
        case HOST__CONTROL_COMMAND__COMMAND_SAVE_STATE: {
            if (!format->save_state) {
                send_error(control_fd, "plugin format does not support state saving");
                break;
            }
            char state_error[512] = {0};
            uint8_t *data = NULL;
            size_t size = 0;
            if (!format->save_state(instance, &data, &size, state_error, sizeof(state_error))) {
                send_error(control_fd, state_error[0] ? state_error : "state save failed");
                free(data);
                break;
            }
            if (!send_state_saved(control_fd, data, size)) {
                send_error(control_fd, "cannot send plugin state");
            }
            free(data);
            break;
        }
        case HOST__CONTROL_COMMAND__COMMAND_LOAD_STATE: {
            if (!format->load_state) {
                send_state_loaded(control_fd, false, "plugin format does not support state loading");
                break;
            }
            char state_error[512] = {0};
            if (!format->load_state(instance, command->load_state->data.data,
                                    command->load_state->data.len, state_error, sizeof(state_error))) {
                send_state_loaded(control_fd, false,
                                  state_error[0] ? state_error : "state load failed");
                break;
            }
            send_state_loaded(control_fd, true, NULL);
            send_parameters(control_fd, instance, format);
            break;
        }
        default:
            break;
        }
    }
}

static void handle_gui_resize(void *data, uint32_t width, uint32_t height) {
    gui_state_t *gui = data;
    if (!gui || !gui->open) return;
    gui_set_bounds(gui, width, height);
}

static int serve_socket(const char *socket_dir, const char *format_name, const char *plugin_path,
                        const char *plugin_id) {
    char error[512] = {0};
    mkdir(socket_dir, 0777);

    char control_path[512];
    char audio_path[512];
    snprintf(control_path, sizeof(control_path), "%s/control.sock", socket_dir);
    snprintf(audio_path, sizeof(audio_path), "%s/audio.sock", socket_dir);

    int control_listen = listen_unix(control_path);
    int audio_listen = listen_unix(audio_path);
    if (control_listen < 0 || audio_listen < 0) {
        fprintf(stderr, "cannot create sockets in %s\n", socket_dir);
        close_sockets(-1, control_listen, audio_listen, control_path, audio_path);
        return 1;
    }

    int control_fd = accept(control_listen, NULL, NULL);
    if (control_fd < 0) {
        fprintf(stderr, "control accept failed\n");
        close_sockets(-1, control_listen, audio_listen, control_path, audio_path);
        return 1;
    }

    const plugin_format_t *format = format_for(format_name);
    if (!format) {
        char message[256];
        snprintf(message, sizeof(message), "unsupported format: %s", format_name);
        send_error(control_fd, message);
        close_sockets(control_fd, control_listen, audio_listen, control_path, audio_path);
        return 1;
    }

    plugin_instance_t *instance = format->load(plugin_path, plugin_id, error, sizeof(error));
    if (!instance) {
        send_error(control_fd, error);
        close_sockets(control_fd, control_listen, audio_listen, control_path, audio_path);
        return 1;
    }
    if (!format->activate(instance, 48000.0, VST_DEMO_MAX_FRAMES, error, sizeof(error))) {
        send_error(control_fd, error);
        format->destroy(instance);
        close_sockets(control_fd, control_listen, audio_listen, control_path, audio_path);
        return 1;
    }

    audio_thread_state_t audio;
    memset(&audio, 0, sizeof(audio));
    audio.instance = instance;
    audio.format = format;
    audio.listen_fd = audio_listen;
    audio.conn_fd = -1;
    pthread_mutex_init(&audio.mutex, NULL);
    pthread_cond_init(&audio.condition, NULL);

    pthread_t audio_thread;
    if (pthread_create(&audio_thread, NULL, audio_thread_main, &audio) != 0) {
        send_error(control_fd, "cannot start audio thread");
        pthread_cond_destroy(&audio.condition);
        pthread_mutex_destroy(&audio.mutex);
        format->deactivate(instance);
        format->destroy(instance);
        close_sockets(control_fd, control_listen, audio_listen, control_path, audio_path);
        return 1;
    }

    pthread_mutex_lock(&audio.mutex);
    while (!audio.started && !audio.failed) {
        pthread_cond_wait(&audio.condition, &audio.mutex);
    }
    bool started = audio.started;
    bool start_failed = audio.failed;
    pthread_mutex_unlock(&audio.mutex);

    if (!started || start_failed) {
        send_error(control_fd, audio.error);
        audio.stop = true;
        if (audio.conn_fd >= 0) shutdown(audio.conn_fd, SHUT_RDWR);
        pthread_join(audio_thread, NULL);
        pthread_cond_destroy(&audio.condition);
        pthread_mutex_destroy(&audio.mutex);
        format->deactivate(instance);
        format->destroy(instance);
        close_sockets(control_fd, control_listen, audio_listen, control_path, audio_path);
        return 1;
    }

    send_ready(control_fd);
    if (!send_parameters(control_fd, instance, format)) {
        fprintf(stderr, "cannot send parameter list\n");
    }

    size_t read_capacity = 64 * 1024;
    uint8_t *read_buffer = malloc(read_capacity);
    if (!read_buffer) {
        send_error(control_fd, "out of memory");
        g_running = 0;
    }
    size_t buffered = 0;
    bool gui_open = false;
    int gui_map_count = 0;
    gui_state_t gui;
    memset(&gui, 0, sizeof(gui));
    if (format->set_gui_resize_callback) {
        format->set_gui_resize_callback(instance, handle_gui_resize, &gui);
    }

    while (g_running && !audio.failed) {
        format->main_thread_tick(instance);
        if (gui_open && (gui_map_count++ % 20) == 0) {
            gui_map_and_focus(&gui);
        }

        struct pollfd descriptor;
        descriptor.fd = control_fd;
        descriptor.events = POLLIN;
        descriptor.revents = 0;
        int ready = poll(&descriptor, 1, 10);
        if (ready > 0 && (descriptor.revents & POLLIN)) {
            if (buffered == read_capacity) {
                if (read_capacity >= (1u << 24)) break;
                size_t capacity = read_capacity * 2;
                if (capacity > (1u << 24)) capacity = (1u << 24);
                uint8_t *grown = realloc(read_buffer, capacity);
                if (!grown) break;
                read_buffer = grown;
                read_capacity = capacity;
            }
            ssize_t received = read(control_fd, read_buffer + buffered, read_capacity - buffered);
            if (received <= 0) break;
            buffered += (size_t)received;

            size_t offset = 0;
            while (offset < buffered) {
                uint8_t type = 0;
                const uint8_t *payload = NULL;
                uint32_t length = 0;
                size_t consumed = 0;
                if (!proto_parse_frame(read_buffer + offset, buffered - offset, &type, &payload, &length, &consumed)) {
                    break;
                }
                if (type == PROTO_FRAME_COMMAND) {
                    Host__CommandBatch *batch = host__command_batch__unpack(NULL, length, payload);
                    if (batch) {
                        handle_command_batch(batch, instance, format, &gui, control_fd, &gui_open);
                        host__command_batch__free_unpacked(batch, NULL);
                    }
                }
                offset += consumed;
            }
            if (offset > 0) {
                memmove(read_buffer, read_buffer + offset, buffered - offset);
                buffered -= offset;
            }
        }

        if (gui_open) {
            uint8_t *jpeg = NULL;
            unsigned long jpeg_size = 0;
            uint16_t width = 0;
            uint16_t height = 0;
            uint32_t sequence = 0;
            if (gui_frame(&gui, &jpeg, &jpeg_size, &width, &height, &sequence)) {
                send_video(control_fd, jpeg, jpeg_size, width, height, sequence);
            }
        }
    }

    free(read_buffer);
    audio.stop = true;
    if (audio.conn_fd >= 0) shutdown(audio.conn_fd, SHUT_RDWR);
    pthread_join(audio_thread, NULL);
    if (audio.failed) {
        send_error(control_fd, audio.error);
        fprintf(stderr, "audio error: %s\n", audio.error);
    }
    if (gui_open) {
        format->gui_destroy(instance);
        gui_window_destroy(&gui);
    }
    format->deactivate(instance);
    format->destroy(instance);
    pthread_cond_destroy(&audio.condition);
    pthread_mutex_destroy(&audio.mutex);
    close_sockets(control_fd, control_listen, audio_listen, control_path, audio_path);
    return 0;
}

int main(int argc, char **argv) {
    XInitThreads();
    signal(SIGINT, handle_signal);
    signal(SIGTERM, handle_signal);
    signal(SIGPIPE, SIG_IGN);

    const char *format_name = NULL;
    const char *plugin_path = NULL;
    const char *plugin_id = NULL;
    const char *wav_path = NULL;
    const char *socket_dir = NULL;
    double seconds = 3.0;
    int note = 60;

    for (int index = 1; index < argc; index++) {
        if (strcmp(argv[index], "--plugin") == 0 && index + 1 < argc) {
            plugin_path = argv[++index];
        } else if (strcmp(argv[index], "--plugin-id") == 0 && index + 1 < argc) {
            plugin_id = argv[++index];
        } else if (strcmp(argv[index], "--render-wav") == 0 && index + 1 < argc) {
            wav_path = argv[++index];
        } else if (strcmp(argv[index], "--sockets") == 0 && index + 1 < argc) {
            socket_dir = argv[++index];
        } else if (strcmp(argv[index], "--seconds") == 0 && index + 1 < argc) {
            seconds = atof(argv[++index]);
        } else if (strcmp(argv[index], "--note") == 0 && index + 1 < argc) {
            note = atoi(argv[++index]);
        } else if (strcmp(argv[index], "--format") == 0 && index + 1 < argc) {
            format_name = argv[++index];
        } else {
            fprintf(stderr, "unknown option: %s\n", argv[index]);
            return 2;
        }
    }

    if (!plugin_path || !format_name) {
        fprintf(stderr, "usage: plugin-host --sockets DIR --plugin PATH --format FORMAT [--plugin-id ID]\n");
        fprintf(stderr, "       plugin-host --render-wav FILE --plugin PATH --format FORMAT [--plugin-id ID] [--seconds N] [--note N]\n");
        return 2;
    }

    if (wav_path) {
        const plugin_format_t *format = format_for(format_name);
        if (!format) {
            fprintf(stderr, "unsupported format: %s\n", format_name);
            return 2;
        }
        return render_wav(wav_path, format, plugin_path, plugin_id, seconds, note);
    }
    if (socket_dir) {
        return serve_socket(socket_dir, format_name, plugin_path, plugin_id);
    }

    fprintf(stderr, "usage: plugin-host --sockets DIR --plugin PATH --format FORMAT [--plugin-id ID]\n");
    return 2;
}
