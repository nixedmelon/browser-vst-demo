#include "clap.h"

#include <clap/clap.h>
#include <clap/ext/params.h>
#include <clap/ext/posix-fd-support.h>
#include <clap/ext/state.h>
#include <dlfcn.h>
#include <fcntl.h>
#include <poll.h>
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>

#define MAX_PORTS 8
#define MAX_CHANNELS 8
#define MAX_EVENTS 256
#define MAX_FDS 16

typedef union clap_event_slot {
    clap_event_note_t note;
    clap_event_param_value_t param;
} clap_event_slot_t;

typedef struct clap_timer_entry {
    clap_id id;
    uint32_t period_ms;
    uint64_t next_ms;
    struct clap_timer_entry *next;
} clap_timer_entry_t;

typedef struct clap_fd_reg {
    int fd;
    clap_posix_fd_flags_t flags;
} clap_fd_reg_t;

typedef struct clap_instance {
    const clap_plugin_t *plugin;
    const clap_plugin_gui_t *gui_ext;
    const clap_plugin_audio_ports_t *audio_ports;
    const clap_plugin_params_t *params;
    const clap_plugin_state_t *state_ext;
    const clap_plugin_posix_fd_support_t *fd_ext;
    void *library;
    const clap_plugin_entry_t *entry;
    clap_host_t host;
    bool active;
    bool started;
    bool has_input;
    uint32_t in_ports;
    uint32_t out_ports;
    uint32_t in_channel_counts[MAX_PORTS];
    uint32_t out_channel_counts[MAX_PORTS];
    uint32_t max_frames;
    float *in_data[MAX_PORTS][MAX_CHANNELS];
    float *out_data[MAX_PORTS][MAX_CHANNELS];
    float *in_ptrs[MAX_PORTS][MAX_CHANNELS];
    float *out_ptrs[MAX_PORTS][MAX_CHANNELS];
    clap_audio_buffer_t in_buffers[MAX_PORTS];
    clap_audio_buffer_t out_buffers[MAX_PORTS];
    clap_event_slot_t events[MAX_EVENTS];
    const clap_event_header_t *event_ptrs[MAX_EVENTS];
    uint32_t event_count;
    clap_input_events_t in_events;
    clap_output_events_t out_events;
    int64_t steady_time;
    clap_event_transport_t transport;
    bool gui_created;
    bool gui_shown;
    plugin_gui_resize_fn resize_callback;
    void *resize_data;
    const clap_plugin_timer_support_t *timer_ext;
    clap_timer_entry_t *timers;
    pthread_mutex_t timer_mutex;
    clap_fd_reg_t fds[MAX_FDS];
    uint32_t fd_count;
    pthread_mutex_t fd_mutex;
    clap_id next_timer_id;
    pthread_t main_thread;
    pthread_t audio_thread;
    volatile bool callback_requested;
    volatile bool restart_requested;
} clap_instance_t;

static uint64_t now_ms(void) {
    struct timespec ts;
    clock_gettime(CLOCK_MONOTONIC, &ts);
    return (uint64_t)ts.tv_sec * 1000u + (uint64_t)ts.tv_nsec / 1000000u;
}

static void set_error(char *error, size_t error_size, const char *message) {
    if (error && error_size > 0) snprintf(error, error_size, "%s", message);
}

static clap_instance_t *instance_of(const clap_host_t *host) {
    return (clap_instance_t *)host->host_data;
}

static void host_log(const clap_host_t *host, clap_log_severity severity, const char *message) {
    (void)host;
    fprintf(stderr, "[clap:%d] %s\n", (int)severity, message ? message : "");
}

static bool host_is_main_thread(const clap_host_t *host) {
    return pthread_equal(pthread_self(), instance_of(host)->main_thread) != 0;
}

static bool host_is_audio_thread(const clap_host_t *host) {
    return pthread_equal(pthread_self(), instance_of(host)->audio_thread) != 0;
}

static void host_request_restart(const clap_host_t *host) {
    instance_of(host)->restart_requested = true;
}

static void host_request_process(const clap_host_t *host) {
    (void)host;
}

static void host_request_callback(const clap_host_t *host) {
    instance_of(host)->callback_requested = true;
}

static void host_gui_resize_hints_changed(const clap_host_t *host) {
    (void)host;
}

static bool host_gui_request_resize(const clap_host_t *host, uint32_t width, uint32_t height) {
    clap_instance_t *instance = instance_of(host);
    if (!instance->resize_callback) return false;
    instance->resize_callback(instance->resize_data, width, height);
    return true;
}

static bool host_gui_request_show(const clap_host_t *host) {
    (void)host;
    return true;
}

static bool host_gui_request_hide(const clap_host_t *host) {
    (void)host;
    return true;
}

static void host_gui_closed(const clap_host_t *host, bool was_destroyed) {
    (void)host;
    (void)was_destroyed;
}

static void host_params_rescan(const clap_host_t *host, clap_param_rescan_flags flags) {
    (void)host;
    (void)flags;
}

static void host_params_clear(const clap_host_t *host, clap_id param_id, clap_param_clear_flags flags) {
    (void)host;
    (void)param_id;
    (void)flags;
}

static void host_params_request_flush(const clap_host_t *host) {
    (void)host;
}

static bool host_audio_ports_is_rescan_flag_supported(const clap_host_t *host, uint32_t flag) {
    (void)host;
    (void)flag;
    return false;
}

static void host_audio_ports_rescan(const clap_host_t *host, uint32_t flags) {
    (void)host;
    (void)flags;
}

static uint32_t host_note_ports_supported_dialects(const clap_host_t *host) {
    (void)host;
    return CLAP_NOTE_DIALECT_CLAP;
}

static void host_note_ports_rescan(const clap_host_t *host, uint32_t flags) {
    (void)host;
    (void)flags;
}

static bool host_timer_register(const clap_host_t *host, uint32_t period_ms, clap_id *timer_id) {
    clap_instance_t *instance = instance_of(host);
    if (period_ms == 0) period_ms = 1;
    clap_timer_entry_t *entry = calloc(1, sizeof(*entry));
    if (!entry) return false;
    pthread_mutex_lock(&instance->timer_mutex);
    entry->id = instance->next_timer_id++;
    entry->period_ms = period_ms;
    entry->next_ms = now_ms() + period_ms;
    entry->next = instance->timers;
    instance->timers = entry;
    *timer_id = entry->id;
    pthread_mutex_unlock(&instance->timer_mutex);
    return true;
}

static bool host_timer_unregister(const clap_host_t *host, clap_id timer_id) {
    clap_instance_t *instance = instance_of(host);
    pthread_mutex_lock(&instance->timer_mutex);
    clap_timer_entry_t **link = &instance->timers;
    while (*link) {
        if ((*link)->id == timer_id) {
            clap_timer_entry_t *entry = *link;
            *link = entry->next;
            free(entry);
            pthread_mutex_unlock(&instance->timer_mutex);
            return true;
        }
        link = &(*link)->next;
    }
    pthread_mutex_unlock(&instance->timer_mutex);
    return false;
}

static bool host_fd_register(const clap_host_t *host, int fd, clap_posix_fd_flags_t flags) {
    clap_instance_t *instance = instance_of(host);
    if (fd < 0 || fcntl(fd, F_GETFD) < 0) return false;
    pthread_mutex_lock(&instance->fd_mutex);
    for (uint32_t index = 0; index < instance->fd_count; index++) {
        if (instance->fds[index].fd == fd) {
            instance->fds[index].flags = flags;
            pthread_mutex_unlock(&instance->fd_mutex);
            return true;
        }
    }
    if (instance->fd_count >= MAX_FDS) {
        pthread_mutex_unlock(&instance->fd_mutex);
        return false;
    }
    instance->fds[instance->fd_count].fd = fd;
    instance->fds[instance->fd_count].flags = flags;
    instance->fd_count++;
    pthread_mutex_unlock(&instance->fd_mutex);
    return true;
}

static bool host_fd_modify(const clap_host_t *host, int fd, clap_posix_fd_flags_t flags) {
    clap_instance_t *instance = instance_of(host);
    pthread_mutex_lock(&instance->fd_mutex);
    for (uint32_t index = 0; index < instance->fd_count; index++) {
        if (instance->fds[index].fd == fd) {
            instance->fds[index].flags = flags;
            pthread_mutex_unlock(&instance->fd_mutex);
            return true;
        }
    }
    pthread_mutex_unlock(&instance->fd_mutex);
    return false;
}

static bool host_fd_unregister(const clap_host_t *host, int fd) {
    clap_instance_t *instance = instance_of(host);
    pthread_mutex_lock(&instance->fd_mutex);
    for (uint32_t index = 0; index < instance->fd_count; index++) {
        if (instance->fds[index].fd == fd) {
            instance->fds[index] = instance->fds[instance->fd_count - 1];
            instance->fd_count--;
            pthread_mutex_unlock(&instance->fd_mutex);
            return true;
        }
    }
    pthread_mutex_unlock(&instance->fd_mutex);
    return false;
}

static const clap_host_log_t log_extension = {.log = host_log};
static const clap_host_thread_check_t thread_check_extension = {
    .is_main_thread = host_is_main_thread,
    .is_audio_thread = host_is_audio_thread,
};
static const clap_host_gui_t gui_host_extension = {
    .resize_hints_changed = host_gui_resize_hints_changed,
    .request_resize = host_gui_request_resize,
    .request_show = host_gui_request_show,
    .request_hide = host_gui_request_hide,
    .closed = host_gui_closed,
};
static const clap_host_params_t params_host_extension = {
    .rescan = host_params_rescan,
    .clear = host_params_clear,
    .request_flush = host_params_request_flush,
};
static const clap_host_audio_ports_t audio_ports_host_extension = {
    .is_rescan_flag_supported = host_audio_ports_is_rescan_flag_supported,
    .rescan = host_audio_ports_rescan,
};
static const clap_host_note_ports_t note_ports_host_extension = {
    .supported_dialects = host_note_ports_supported_dialects,
    .rescan = host_note_ports_rescan,
};
static const clap_host_timer_support_t timer_support_extension = {
    .register_timer = host_timer_register,
    .unregister_timer = host_timer_unregister,
};

static const clap_host_posix_fd_support_t posix_fd_support_extension = {
    .register_fd = host_fd_register,
    .modify_fd = host_fd_modify,
    .unregister_fd = host_fd_unregister,
};

static const void *host_get_extension(const clap_host_t *host, const char *id) {
    (void)host;
    if (strcmp(id, CLAP_EXT_LOG) == 0) return &log_extension;
    if (strcmp(id, CLAP_EXT_THREAD_CHECK) == 0) return &thread_check_extension;
    if (strcmp(id, CLAP_EXT_GUI) == 0) return &gui_host_extension;
    if (strcmp(id, CLAP_EXT_PARAMS) == 0) return &params_host_extension;
    if (strcmp(id, CLAP_EXT_AUDIO_PORTS) == 0) return &audio_ports_host_extension;
    if (strcmp(id, CLAP_EXT_NOTE_PORTS) == 0) return &note_ports_host_extension;
    if (strcmp(id, CLAP_EXT_TIMER_SUPPORT) == 0) return &timer_support_extension;
    if (strcmp(id, CLAP_EXT_POSIX_FD_SUPPORT) == 0) return &posix_fd_support_extension;
    return NULL;
}

static uint32_t in_events_size(const clap_input_events_t *list) {
    return ((clap_instance_t *)list->ctx)->event_count;
}

static const clap_event_header_t *in_events_get(const clap_input_events_t *list, uint32_t index) {
    clap_instance_t *instance = list->ctx;
    if (index >= instance->event_count) return NULL;
    return instance->event_ptrs[index];
}

static bool out_events_try_push(const clap_output_events_t *list, const clap_event_header_t *event) {
    (void)list;
    (void)event;
    return false;
}

static void add_note_event(clap_instance_t *instance, int16_t key, double velocity, uint16_t type) {
    if (instance->event_count >= MAX_EVENTS) return;
    clap_event_slot_t *slot = &instance->events[instance->event_count];
    memset(slot, 0, sizeof(*slot));
    slot->note.header.size = sizeof(clap_event_note_t);
    slot->note.header.time = 0;
    slot->note.header.space_id = CLAP_CORE_EVENT_SPACE_ID;
    slot->note.header.type = type;
    slot->note.note_id = -1;
    slot->note.port_index = -1;
    slot->note.channel = 0;
    slot->note.key = key;
    slot->note.velocity = velocity;
    instance->event_ptrs[instance->event_count] = &slot->note.header;
    instance->event_count++;
}

static void add_param_event(clap_instance_t *instance, uint32_t id, double value) {
    if (instance->event_count >= MAX_EVENTS) return;
    clap_event_slot_t *slot = &instance->events[instance->event_count];
    memset(slot, 0, sizeof(*slot));
    slot->param.header.size = sizeof(clap_event_param_value_t);
    slot->param.header.time = 0;
    slot->param.header.space_id = CLAP_CORE_EVENT_SPACE_ID;
    slot->param.header.type = CLAP_EVENT_PARAM_VALUE;
    slot->param.param_id = id;
    slot->param.note_id = -1;
    slot->param.port_index = -1;
    slot->param.channel = -1;
    slot->param.key = -1;
    slot->param.value = value;
    instance->event_ptrs[instance->event_count] = &slot->param.header;
    instance->event_count++;
}

static plugin_instance_t *clap_load(const char *plugin_path, const char *plugin_id, char *error, size_t error_size) {
    clap_instance_t *instance = calloc(1, sizeof(*instance));
    if (!instance) {
        set_error(error, error_size, "cannot allocate plugin instance");
        return NULL;
    }
    pthread_mutex_init(&instance->timer_mutex, NULL);
    pthread_mutex_init(&instance->fd_mutex, NULL);
    instance->next_timer_id = 1;
    instance->main_thread = pthread_self();
    instance->audio_thread = pthread_self();
    bool entry_ready = false;

    instance->library = dlopen(plugin_path, RTLD_NOW | RTLD_LOCAL);
    if (!instance->library) {
        set_error(error, error_size, dlerror());
        goto fail;
    }
    instance->entry = (const clap_plugin_entry_t *)dlsym(instance->library, "clap_entry");
    if (!instance->entry) {
        set_error(error, error_size, "clap_entry not found");
        goto fail;
    }
    if (!instance->entry->init(plugin_path)) {
        set_error(error, error_size, "clap_entry init failed");
        goto fail;
    }
    entry_ready = true;

    const clap_plugin_factory_t *factory =
        (const clap_plugin_factory_t *)instance->entry->get_factory(CLAP_PLUGIN_FACTORY_ID);
    if (!factory) {
        set_error(error, error_size, "plugin factory not found");
        goto fail;
    }

    const char *selected_id = plugin_id;
    if (!selected_id || !*selected_id) {
        const clap_plugin_descriptor_t *descriptor = factory->get_plugin_descriptor(factory, 0);
        selected_id = descriptor ? descriptor->id : NULL;
    }
    if (!selected_id) {
        set_error(error, error_size, "no plugin descriptor");
        goto fail;
    }

    instance->host.clap_version.major = CLAP_VERSION_MAJOR;
    instance->host.clap_version.minor = CLAP_VERSION_MINOR;
    instance->host.clap_version.revision = CLAP_VERSION_REVISION;
    instance->host.host_data = instance;
    instance->host.name = "vst-browser-demo";
    instance->host.vendor = "local";
    instance->host.url = "";
    instance->host.version = "0.0.1";
    instance->host.get_extension = host_get_extension;
    instance->host.request_restart = host_request_restart;
    instance->host.request_process = host_request_process;
    instance->host.request_callback = host_request_callback;

    instance->plugin = factory->create_plugin(factory, &instance->host, selected_id);
    if (!instance->plugin) {
        set_error(error, error_size, "create_plugin failed");
        goto fail;
    }
    if (!instance->plugin->init(instance->plugin)) {
        set_error(error, error_size, "plugin init failed");
        goto fail;
    }

    instance->gui_ext = (const clap_plugin_gui_t *)instance->plugin->get_extension(instance->plugin, CLAP_EXT_GUI);
    instance->audio_ports =
        (const clap_plugin_audio_ports_t *)instance->plugin->get_extension(instance->plugin, CLAP_EXT_AUDIO_PORTS);
    instance->params = (const clap_plugin_params_t *)instance->plugin->get_extension(instance->plugin, CLAP_EXT_PARAMS);
    instance->state_ext = (const clap_plugin_state_t *)instance->plugin->get_extension(instance->plugin, CLAP_EXT_STATE);
    instance->timer_ext =
        (const clap_plugin_timer_support_t *)instance->plugin->get_extension(instance->plugin, CLAP_EXT_TIMER_SUPPORT);
    instance->fd_ext = (const clap_plugin_posix_fd_support_t *)instance->plugin->get_extension(
        instance->plugin, CLAP_EXT_POSIX_FD_SUPPORT);

    instance->in_events.ctx = instance;
    instance->in_events.size = in_events_size;
    instance->in_events.get = in_events_get;
    instance->out_events.ctx = instance;
    instance->out_events.try_push = out_events_try_push;

    instance->transport.header.size = sizeof(clap_event_transport_t);
    instance->transport.header.time = 0;
    instance->transport.header.space_id = CLAP_CORE_EVENT_SPACE_ID;
    instance->transport.header.type = CLAP_EVENT_TRANSPORT;
    instance->transport.flags =
        CLAP_TRANSPORT_HAS_TEMPO | CLAP_TRANSPORT_HAS_TIME_SIGNATURE | CLAP_TRANSPORT_IS_PLAYING;
    instance->transport.tempo = 120.0;
    instance->transport.tsig_num = 4;
    instance->transport.tsig_denom = 4;

    return (plugin_instance_t *)instance;

fail:
    if (instance->plugin) instance->plugin->destroy(instance->plugin);
    if (entry_ready) instance->entry->deinit();
    if (instance->library) dlclose(instance->library);
    pthread_mutex_destroy(&instance->fd_mutex);
    pthread_mutex_destroy(&instance->timer_mutex);
    free(instance);
    return NULL;
}

static bool clap_activate(plugin_instance_t *base, double sample_rate, uint32_t max_frames, char *error,
                          size_t error_size) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance->audio_ports) {
        set_error(error, error_size, "plugin has no audio ports");
        return false;
    }
    instance->max_frames = max_frames > VST_DEMO_MAX_FRAMES ? VST_DEMO_MAX_FRAMES : max_frames;
    instance->in_ports = instance->audio_ports->count(instance->plugin, true);
    instance->out_ports = instance->audio_ports->count(instance->plugin, false);
    if (instance->in_ports > MAX_PORTS) instance->in_ports = MAX_PORTS;
    if (instance->out_ports > MAX_PORTS) instance->out_ports = MAX_PORTS;
    if (instance->out_ports == 0) {
        set_error(error, error_size, "plugin has no audio output");
        return false;
    }
    instance->has_input = instance->in_ports > 0;

    for (uint32_t port = 0; port < instance->in_ports; port++) {
        clap_audio_port_info_t info;
        if (!instance->audio_ports->get(instance->plugin, port, true, &info)) {
            set_error(error, error_size, "cannot read input port");
            return false;
        }
        uint32_t channels = info.channel_count > MAX_CHANNELS ? MAX_CHANNELS : info.channel_count;
        instance->in_channel_counts[port] = channels;
        for (uint32_t channel = 0; channel < channels; channel++) {
            instance->in_data[port][channel] = calloc(instance->max_frames, sizeof(float));
            if (!instance->in_data[port][channel]) {
                set_error(error, error_size, "cannot allocate input buffer");
                return false;
            }
            instance->in_ptrs[port][channel] = instance->in_data[port][channel];
        }
        instance->in_buffers[port].data32 = instance->in_ptrs[port];
        instance->in_buffers[port].channel_count = channels;
    }

    for (uint32_t port = 0; port < instance->out_ports; port++) {
        clap_audio_port_info_t info;
        if (!instance->audio_ports->get(instance->plugin, port, false, &info)) {
            set_error(error, error_size, "cannot read output port");
            return false;
        }
        uint32_t channels = info.channel_count > MAX_CHANNELS ? MAX_CHANNELS : info.channel_count;
        instance->out_channel_counts[port] = channels;
        for (uint32_t channel = 0; channel < channels; channel++) {
            instance->out_data[port][channel] = calloc(instance->max_frames, sizeof(float));
            if (!instance->out_data[port][channel]) {
                set_error(error, error_size, "cannot allocate output buffer");
                return false;
            }
            instance->out_ptrs[port][channel] = instance->out_data[port][channel];
        }
        instance->out_buffers[port].data32 = instance->out_ptrs[port];
        instance->out_buffers[port].channel_count = channels;
    }

    if (!instance->plugin->activate(instance->plugin, sample_rate, 1, instance->max_frames)) {
        set_error(error, error_size, "plugin activate failed");
        return false;
    }
    instance->active = true;
    return true;
}

static bool clap_start(plugin_instance_t *base, char *error, size_t error_size) {
    clap_instance_t *instance = (clap_instance_t *)base;
    instance->audio_thread = pthread_self();
    if (!instance->plugin->start_processing(instance->plugin)) {
        set_error(error, error_size, "plugin start_processing failed");
        return false;
    }
    instance->started = true;
    return true;
}

static void clap_stop(plugin_instance_t *base) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance->started) return;
    instance->plugin->stop_processing(instance->plugin);
    instance->started = false;
}

static void clap_deactivate(plugin_instance_t *base) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance->active) return;
    instance->plugin->deactivate(instance->plugin);
    instance->active = false;
}

static bool clap_process(plugin_instance_t *base, const float *input, float *output, uint32_t frames, char *error,
                         size_t error_size) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (frames > instance->max_frames) {
        set_error(error, error_size, "block exceeds maximum frame count");
        return false;
    }

    for (uint32_t port = 0; port < instance->in_ports; port++) {
        for (uint32_t channel = 0; channel < instance->in_channel_counts[port]; channel++) {
            memset(instance->in_data[port][channel], 0, (size_t)frames * sizeof(float));
        }
    }
    if (instance->has_input && input && instance->in_channel_counts[0] > 0) {
        for (uint32_t frame = 0; frame < frames; frame++) {
            instance->in_data[0][0][frame] = input[2 * frame];
            if (instance->in_channel_counts[0] > 1) {
                instance->in_data[0][1][frame] = input[2 * frame + 1];
            }
        }
    }

    clap_process_t process;
    memset(&process, 0, sizeof(process));
    process.steady_time = instance->steady_time;
    process.frames_count = frames;
    process.transport = &instance->transport;
    process.audio_inputs = instance->in_buffers;
    process.audio_inputs_count = instance->in_ports;
    process.audio_outputs = instance->out_buffers;
    process.audio_outputs_count = instance->out_ports;
    process.in_events = &instance->in_events;
    process.out_events = &instance->out_events;

    clap_process_status status = instance->plugin->process(instance->plugin, &process);
    instance->steady_time += frames;
    instance->event_count = 0;

    if (status == CLAP_PROCESS_ERROR) {
        set_error(error, error_size, "plugin process failed");
        return false;
    }

    if (instance->out_channel_counts[0] == 0) {
        memset(output, 0, (size_t)frames * 2 * sizeof(float));
        return true;
    }
    for (uint32_t frame = 0; frame < frames; frame++) {
        float left = instance->out_data[0][0][frame];
        float right = instance->out_channel_counts[0] > 1 ? instance->out_data[0][1][frame] : left;
        output[2 * frame] = left;
        output[2 * frame + 1] = right;
    }
    return true;
}

static void clap_note_on(plugin_instance_t *base, int16_t key, double velocity) {
    add_note_event((clap_instance_t *)base, key, velocity, CLAP_EVENT_NOTE_ON);
}

static void clap_note_off(plugin_instance_t *base, int16_t key) {
    add_note_event((clap_instance_t *)base, key, -1.0, CLAP_EVENT_NOTE_OFF);
}

static void clap_set_param(plugin_instance_t *base, uint32_t id, double value) {
    add_param_event((clap_instance_t *)base, id, value);
}

static uint32_t clap_param_count(plugin_instance_t *base) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance || !instance->params || !instance->params->count) return 0;
    return instance->params->count(instance->plugin);
}

static bool clap_param_info(plugin_instance_t *base, uint32_t index, plugin_param_info_t *info) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance || !instance->params || !instance->params->get_info || !info) return false;

    clap_param_info_t param;
    memset(&param, 0, sizeof(param));
    if (!instance->params->get_info(instance->plugin, index, &param)) return false;

    memset(info, 0, sizeof(*info));
    info->id = param.id;
    if (param.flags & CLAP_PARAM_IS_AUTOMATABLE) info->flags |= PLUGIN_PARAM_AUTOMATABLE;
    if (param.flags & CLAP_PARAM_IS_READONLY) info->flags |= PLUGIN_PARAM_READ_ONLY;
    if (param.flags & CLAP_PARAM_IS_HIDDEN) info->flags |= PLUGIN_PARAM_HIDDEN;
    if (param.flags & CLAP_PARAM_IS_STEPPED) info->flags |= PLUGIN_PARAM_STEPPED;
    if (param.flags & CLAP_PARAM_IS_ENUM) info->flags |= PLUGIN_PARAM_ENUM;
    if (param.flags & CLAP_PARAM_IS_BYPASS) info->flags |= PLUGIN_PARAM_BYPASS;
    info->min_value = param.min_value;
    info->max_value = param.max_value;
    info->default_value = param.default_value;

    double value = param.default_value;
    if (instance->params->get_value) instance->params->get_value(instance->plugin, param.id, &value);
    info->value = value;

    snprintf(info->name, sizeof(info->name), "%s", param.name);
    snprintf(info->module, sizeof(info->module), "%s", param.module);
    if (instance->params->value_to_text) {
        instance->params->value_to_text(instance->plugin, param.id, value, info->text, sizeof(info->text));
    }
    return true;
}

static bool clap_has_audio_input(plugin_instance_t *base) {
    return ((clap_instance_t *)base)->has_input;
}

static void clap_gui_destroy(plugin_instance_t *base);

static bool clap_gui_create(plugin_instance_t *base, unsigned long parent_window, uint32_t *width, uint32_t *height,
                            char *error, size_t error_size) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance->gui_ext) {
        set_error(error, error_size, "plugin has no gui extension");
        return false;
    }
    if (!instance->gui_ext->is_api_supported(instance->plugin, CLAP_WINDOW_API_X11, false)) {
        set_error(error, error_size, "plugin does not support x11");
        return false;
    }
    if (!instance->gui_ext->create(instance->plugin, CLAP_WINDOW_API_X11, false)) {
        set_error(error, error_size, "plugin gui create failed");
        return false;
    }
    instance->gui_created = true;
    instance->gui_ext->set_scale(instance->plugin, 1.0);

    uint32_t requested_width = *width ? *width : 800;
    uint32_t requested_height = *height ? *height : 600;
    instance->gui_ext->get_size(instance->plugin, &requested_width, &requested_height);
    instance->gui_ext->adjust_size(instance->plugin, &requested_width, &requested_height);

    clap_window_t window = {0};
    window.api = CLAP_WINDOW_API_X11;
    window.x11 = (clap_xwnd)parent_window;
    if (!instance->gui_ext->set_parent(instance->plugin, &window)) {
        clap_gui_destroy(base);
        set_error(error, error_size, "plugin set_parent failed");
        return false;
    }
    if (!instance->gui_ext->show(instance->plugin)) {
        clap_gui_destroy(base);
        set_error(error, error_size, "plugin show failed");
        return false;
    }

    instance->gui_shown = true;
    *width = requested_width;
    *height = requested_height;
    return true;
}

static void clap_set_gui_resize_callback(plugin_instance_t *base, plugin_gui_resize_fn callback, void *data) {
    clap_instance_t *instance = (clap_instance_t *)base;
    instance->resize_callback = callback;
    instance->resize_data = data;
}

static void clap_gui_destroy(plugin_instance_t *base) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance->gui_created) return;
    if (instance->gui_ext) {
        if (instance->gui_shown) instance->gui_ext->hide(instance->plugin);
        instance->gui_ext->destroy(instance->plugin);
    }
    instance->gui_created = false;
    instance->gui_shown = false;
}

static void clap_service_fds(clap_instance_t *instance) {
    if (!instance->fd_ext || !instance->fd_ext->on_fd) return;

    struct pollfd descriptors[MAX_FDS];
    int fds[MAX_FDS];
    uint32_t count = 0;
    pthread_mutex_lock(&instance->fd_mutex);
    for (uint32_t index = 0; index < instance->fd_count; index++) {
        clap_posix_fd_flags_t flags = instance->fds[index].flags;
        short events = 0;
        if (flags & CLAP_POSIX_FD_READ) events |= POLLIN;
        if (flags & CLAP_POSIX_FD_WRITE) events |= POLLOUT;
        descriptors[count].fd = instance->fds[index].fd;
        descriptors[count].events = events;
        descriptors[count].revents = 0;
        fds[count] = instance->fds[index].fd;
        count++;
    }
    pthread_mutex_unlock(&instance->fd_mutex);

    if (count == 0) return;
    if (poll(descriptors, count, 0) <= 0) return;

    for (uint32_t index = 0; index < count; index++) {
        short revents = descriptors[index].revents;
        if (!revents) continue;

        clap_posix_fd_flags_t current = 0;
        bool present = false;
        pthread_mutex_lock(&instance->fd_mutex);
        for (uint32_t slot = 0; slot < instance->fd_count; slot++) {
            if (instance->fds[slot].fd == fds[index]) {
                current = instance->fds[slot].flags;
                present = true;
                break;
            }
        }
        pthread_mutex_unlock(&instance->fd_mutex);
        if (!present) continue;

        clap_posix_fd_flags_t flags = 0;
        if ((revents & (POLLIN | POLLHUP)) && (current & CLAP_POSIX_FD_READ)) flags |= CLAP_POSIX_FD_READ;
        if ((revents & POLLOUT) && (current & CLAP_POSIX_FD_WRITE)) flags |= CLAP_POSIX_FD_WRITE;
        if (revents & (POLLERR | POLLHUP | POLLNVAL)) flags |= CLAP_POSIX_FD_ERROR;
        if (flags) instance->fd_ext->on_fd(instance->plugin, fds[index], flags);
    }
}

static void clap_main_thread_tick(plugin_instance_t *base) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (instance->callback_requested) {
        instance->callback_requested = false;
        instance->plugin->on_main_thread(instance->plugin);
    }
    instance->restart_requested = false;
    clap_service_fds(instance);
    if (!instance->timer_ext) return;

    uint64_t now = now_ms();
    clap_id due[32];
    size_t due_count = 0;
    pthread_mutex_lock(&instance->timer_mutex);
    for (clap_timer_entry_t *entry = instance->timers; entry && due_count < 32; entry = entry->next) {
        if (now < entry->next_ms) continue;
        due[due_count++] = entry->id;
        entry->next_ms = now + entry->period_ms;
    }
    pthread_mutex_unlock(&instance->timer_mutex);

    for (size_t index = 0; index < due_count; index++) {
        instance->timer_ext->on_timer(instance->plugin, due[index]);
    }
}

typedef struct clap_state_output {
    clap_ostream_t stream;
    uint8_t *data;
    size_t size;
    size_t capacity;
} clap_state_output_t;

typedef struct clap_state_input {
    clap_istream_t stream;
    const uint8_t *data;
    size_t size;
    size_t position;
} clap_state_input_t;

static int64_t clap_state_write(const clap_ostream_t *stream, const void *buffer, uint64_t size) {
    clap_state_output_t *output = (clap_state_output_t *)stream->ctx;
    if (size > SIZE_MAX - output->size) return -1;
    size_t needed = output->size + (size_t)size;
    if (needed > output->capacity) {
        size_t capacity = output->capacity ? output->capacity : 65536;
        while (capacity < needed) {
            if (capacity > SIZE_MAX / 2) {
                capacity = needed;
                break;
            }
            capacity *= 2;
        }
        uint8_t *data = realloc(output->data, capacity);
        if (!data) return -1;
        output->data = data;
        output->capacity = capacity;
    }
    memcpy(output->data + output->size, buffer, (size_t)size);
    output->size = needed;
    return (int64_t)size;
}

static int64_t clap_state_read(const clap_istream_t *stream, void *buffer, uint64_t size) {
    clap_state_input_t *input = (clap_state_input_t *)stream->ctx;
    if (input->position >= input->size) return 0;
    size_t available = input->size - input->position;
    if (size > available) size = available;
    memcpy(buffer, input->data + input->position, (size_t)size);
    input->position += (size_t)size;
    return (int64_t)size;
}

static bool clap_save_state(plugin_instance_t *base, uint8_t **data, size_t *size, char *error,
                            size_t error_size) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance || !instance->state_ext || !instance->state_ext->save) {
        set_error(error, error_size, "plugin does not support state saving");
        return false;
    }
    clap_state_output_t output;
    memset(&output, 0, sizeof(output));
    output.stream.ctx = &output;
    output.stream.write = clap_state_write;
    if (!instance->state_ext->save(instance->plugin, &output.stream)) {
        free(output.data);
        set_error(error, error_size, "plugin rejected state save");
        return false;
    }
    if (!output.data) {
        output.data = malloc(1);
        output.size = 0;
    }
    *data = output.data;
    *size = output.size;
    return true;
}

static bool clap_load_state(plugin_instance_t *base, const uint8_t *data, size_t size, char *error,
                            size_t error_size) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance || !instance->state_ext || !instance->state_ext->load) {
        set_error(error, error_size, "plugin does not support state loading");
        return false;
    }
    clap_state_input_t input;
    input.stream.ctx = &input;
    input.stream.read = clap_state_read;
    input.data = data;
    input.size = size;
    input.position = 0;
    if (!instance->state_ext->load(instance->plugin, &input.stream)) {
        set_error(error, error_size, "plugin rejected state load");
        return false;
    }
    return true;
}

static void clap_destroy(plugin_instance_t *base) {
    clap_instance_t *instance = (clap_instance_t *)base;
    if (!instance) return;
    if (instance->started) clap_stop(base);
    if (instance->gui_created) clap_gui_destroy(base);
    if (instance->active) clap_deactivate(base);
    if (instance->plugin) instance->plugin->destroy(instance->plugin);
    if (instance->entry) instance->entry->deinit();
    if (instance->library) dlclose(instance->library);
    for (uint32_t port = 0; port < MAX_PORTS; port++) {
        for (uint32_t channel = 0; channel < MAX_CHANNELS; channel++) {
            free(instance->in_data[port][channel]);
            free(instance->out_data[port][channel]);
        }
    }

    pthread_mutex_lock(&instance->fd_mutex);
    instance->fd_count = 0;
    pthread_mutex_unlock(&instance->fd_mutex);
    pthread_mutex_destroy(&instance->fd_mutex);

    pthread_mutex_lock(&instance->timer_mutex);
    clap_timer_entry_t *timer = instance->timers;
    while (timer) {
        clap_timer_entry_t *next = timer->next;
        free(timer);
        timer = next;
    }
    instance->timers = NULL;
    pthread_mutex_unlock(&instance->timer_mutex);
    pthread_mutex_destroy(&instance->timer_mutex);

    free(instance);
}

static const plugin_format_t clap_plugin_format = {
    .name = "clap",
    .load = clap_load,
    .destroy = clap_destroy,
    .activate = clap_activate,
    .start = clap_start,
    .stop = clap_stop,
    .deactivate = clap_deactivate,
    .process = clap_process,
    .note_on = clap_note_on,
    .note_off = clap_note_off,
    .set_param = clap_set_param,
    .has_audio_input = clap_has_audio_input,
    .gui_create = clap_gui_create,
    .gui_destroy = clap_gui_destroy,
    .set_gui_resize_callback = clap_set_gui_resize_callback,
    .main_thread_tick = clap_main_thread_tick,
    .param_count = clap_param_count,
    .param_info = clap_param_info,
    .save_state = clap_save_state,
    .load_state = clap_load_state,
};

const plugin_format_t *clap_format(void) {
    return &clap_plugin_format;
}
