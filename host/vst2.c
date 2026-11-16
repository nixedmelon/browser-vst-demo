#include "vst2.h"
#include "vestige.h"

#include <dlfcn.h>
#include <pthread.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define VST2_MAX_EVENTS 256

#define VST2_EFF_GET_PARAM_LABEL 6
#define VST2_EFF_GET_PARAM_DISPLAY 7
#define VST2_EFF_GET_CHUNK 23
#define VST2_EFF_SET_CHUNK 24

typedef AEffect *(*vst2_entry_t)(audioMasterCallback);

typedef struct vst2_rect {
    int16_t top;
    int16_t left;
    int16_t bottom;
    int16_t right;
} vst2_rect_t;

typedef struct vst2_instance {
    void *library;
    AEffect *effect;
    double sample_rate;
    uint32_t max_frames;
    bool mains_open;
    bool processing;
    bool gui_open;
    bool need_idle;
    char *plugin_dir;
    float *input_left;
    float *input_right;
    float *output_left;
    float *output_right;
    VstMidiEvent events[VST2_MAX_EVENTS];
    int event_count;
    VstTimeInfo time_info;
    double sample_pos;
    pthread_t audio_thread;
    bool audio_thread_valid;
} vst2_instance_t;

static vst2_instance_t *g_instance;

static void set_error(char *error, size_t error_size, const char *message) {
    if (error && error_size > 0) snprintf(error, error_size, "%s", message);
}

static bool can_do(const char *name) {
    static const char *allowed[] = {
        "supplyVstEvents",
        "receiveVstEvents",
        "sendVstEvents",
        "sendVstMidiEvent",
        "receiveVstMidiEvent",
        "reportConnectionChanges",
        "acceptIOChanges",
        "sizeWindow",
        "offline",
        "openFileSelector",
        "closeFileSelector",
        "startStopProcess",
        "sendVstTimeInfo",
    };
    if (!name) return false;
    for (size_t index = 0; index < sizeof(allowed) / sizeof(allowed[0]); index++) {
        if (strcmp(name, allowed[index]) == 0) return true;
    }
    return false;
}

static void copy_string(char *destination, const char *source) {
    if (!destination) return;
    snprintf(destination, VestigeMaxNameLen, "%s", source);
}

static intptr_t vst2_host_callback(AEffect *effect, int32_t opcode, int32_t index, intptr_t value, void *ptr,
                                   float opt) {
    (void)index;
    (void)value;
    (void)opt;

    vst2_instance_t *instance = g_instance;
    if (!instance) return 0;

    switch (opcode) {
    case audioMasterVersion:
        return 2400;
    case audioMasterGetSampleRate:
        return (intptr_t)instance->sample_rate;
    case audioMasterGetBlockSize:
        return (intptr_t)instance->max_frames;
    case audioMasterGetCurrentProcessLevel:
        if (instance->audio_thread_valid && pthread_equal(pthread_self(), instance->audio_thread)) return 2;
        return 1;
    case audioMasterGetTime: {
        VstTimeInfo *info = &instance->time_info;
        info->samplePos = instance->sample_pos;
        info->sampleRate = instance->sample_rate;
        info->tempo = 120.0;
        info->timeSigNumerator = 4;
        info->timeSigDenominator = 4;
        info->flags = kVstTransportPlaying | kVstTempoValid | kVstTimeSigValid;
        return (intptr_t)info;
    }
    case audioMasterGetVendorString:
        copy_string(ptr, "vst-browser-demo");
        return 1;
    case audioMasterGetProductString:
        copy_string(ptr, "vst-browser-demo");
        return 1;
    case audioMasterGetVendorVersion:
        return 1;
    case audioMasterCanDo:
        return can_do(ptr) ? 1 : 0;
    case audioMasterGetLanguage:
        return kVstLangEnglish;
    case audioMasterGetDirectory:
        return (intptr_t)instance->plugin_dir;
    case audioMasterNeedIdle:
        instance->need_idle = true;
        return 1;
    case audioMasterWillReplaceOrAccumulate:
        return 1;
    case audioMasterGetNumAutomatableParameters:
        return effect ? effect->numParams : 0;
    case audioMasterGetParameterQuantization:
        return 1;
    case audioMasterGetAutomationState:
        return 3;
    case audioMasterTempoAt:
        return 120;
    case audioMasterIOChanged:
        return 0;
    default:
        return 0;
    }
}

static plugin_instance_t *vst2_load(const char *plugin_path, const char *plugin_id, char *error, size_t error_size) {
    (void)plugin_id;

    vst2_instance_t *instance = calloc(1, sizeof(*instance));
    if (!instance) {
        set_error(error, error_size, "out of memory");
        return NULL;
    }
    instance->sample_rate = 48000.0;
    instance->max_frames = VST_DEMO_MAX_FRAMES;
    instance->plugin_dir = strdup(plugin_path);
    if (instance->plugin_dir) {
        char *slash = strrchr(instance->plugin_dir, '/');
        if (slash) {
            if (slash == instance->plugin_dir) {
                slash[1] = '\0';
            } else {
                *slash = '\0';
            }
        }
    }

    instance->library = dlopen(plugin_path, RTLD_NOW | RTLD_LOCAL);
    if (!instance->library) {
        const char *message = dlerror();
        set_error(error, error_size, message ? message : "cannot load plugin library");
        free(instance->plugin_dir);
        free(instance);
        return NULL;
    }

    vst2_entry_t entry = (vst2_entry_t)dlsym(instance->library, "VSTPluginMain");
    if (!entry) entry = (vst2_entry_t)dlsym(instance->library, "main");
    if (!entry) {
        set_error(error, error_size, "VSTPluginMain not found");
        dlclose(instance->library);
        free(instance->plugin_dir);
        free(instance);
        return NULL;
    }

    g_instance = instance;
    instance->effect = entry(vst2_host_callback);
    if (!instance->effect || instance->effect->magic != kEffectMagic) {
        set_error(error, error_size, "plugin entry returned an invalid AEffect");
        g_instance = NULL;
        instance->effect = NULL;
        dlclose(instance->library);
        free(instance->plugin_dir);
        free(instance);
        return NULL;
    }
    if (!instance->effect->dispatcher || (!instance->effect->processReplacing && !instance->effect->process)) {
        set_error(error, error_size, "plugin has no dispatcher or process function");
        g_instance = NULL;
        instance->effect = NULL;
        dlclose(instance->library);
        free(instance->plugin_dir);
        free(instance);
        return NULL;
    }
    if (instance->effect->numOutputs < 1) {
        set_error(error, error_size, "plugin has no audio outputs");
        g_instance = NULL;
        instance->effect = NULL;
        dlclose(instance->library);
        free(instance->plugin_dir);
        free(instance);
        return NULL;
    }

    instance->effect->dispatcher(instance->effect, effOpen, 0, 0, NULL, 0);
    return (plugin_instance_t *)instance;
}

static void free_buffers(vst2_instance_t *instance) {
    free(instance->input_left);
    free(instance->input_right);
    free(instance->output_left);
    free(instance->output_right);
    instance->input_left = NULL;
    instance->input_right = NULL;
    instance->output_left = NULL;
    instance->output_right = NULL;
}

static void vst2_destroy(plugin_instance_t *base) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance) return;

    if (instance->effect) {
        if (instance->gui_open) {
            instance->effect->dispatcher(instance->effect, effEditClose, 0, 0, NULL, 0);
            instance->gui_open = false;
        }
        if (instance->mains_open) {
            instance->effect->dispatcher(instance->effect, effMainsChanged, 0, 0, NULL, 0);
            instance->mains_open = false;
        }
        instance->effect->dispatcher(instance->effect, effClose, 0, 0, NULL, 0);
    }
    free_buffers(instance);
    free(instance->plugin_dir);
    if (g_instance == instance) g_instance = NULL;
    if (instance->library) dlclose(instance->library);
    free(instance);
}

static bool vst2_activate(plugin_instance_t *base, double sample_rate, uint32_t max_frames, char *error,
                          size_t error_size) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }
    if (max_frames > VST_DEMO_MAX_FRAMES) max_frames = VST_DEMO_MAX_FRAMES;
    if (max_frames == 0) max_frames = VST_DEMO_BLOCK_FRAMES;

    free_buffers(instance);
    instance->input_left = calloc(max_frames, sizeof(float));
    instance->input_right = calloc(max_frames, sizeof(float));
    instance->output_left = calloc(max_frames, sizeof(float));
    instance->output_right = calloc(max_frames, sizeof(float));
    if (!instance->input_left || !instance->input_right || !instance->output_left || !instance->output_right) {
        free_buffers(instance);
        set_error(error, error_size, "cannot allocate audio buffers");
        return false;
    }

    instance->sample_rate = sample_rate;
    instance->max_frames = max_frames;
    instance->effect->dispatcher(instance->effect, effSetSampleRate, 0, 0, NULL, (float)sample_rate);
    instance->effect->dispatcher(instance->effect, effSetBlockSize, 0, (intptr_t)max_frames, NULL, 0);
    instance->effect->dispatcher(instance->effect, effMainsChanged, 0, 1, NULL, 0);
    instance->mains_open = true;
    return true;
}

static bool vst2_start(plugin_instance_t *base, char *error, size_t error_size) {
    (void)error;
    (void)error_size;
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect) return false;
    instance->audio_thread = pthread_self();
    instance->audio_thread_valid = true;
    instance->effect->dispatcher(instance->effect, effStartProcess, 0, 0, NULL, 0);
    instance->processing = true;
    return true;
}

static void vst2_stop(plugin_instance_t *base) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect || !instance->processing) return;
    instance->effect->dispatcher(instance->effect, effStopProcess, 0, 0, NULL, 0);
    instance->processing = false;
    instance->audio_thread_valid = false;
}

static void vst2_deactivate(plugin_instance_t *base) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect) return;
    if (instance->mains_open) {
        instance->effect->dispatcher(instance->effect, effMainsChanged, 0, 0, NULL, 0);
        instance->mains_open = false;
    }
    free_buffers(instance);
}

static bool vst2_process(plugin_instance_t *base, const float *input, float *output, uint32_t frames, char *error,
                         size_t error_size) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }
    if (frames > instance->max_frames) {
        set_error(error, error_size, "block is larger than the activated size");
        return false;
    }
    if (!instance->input_left || !instance->output_left) {
        set_error(error, error_size, "plugin is not activated");
        return false;
    }

    if (instance->event_count > 0) {
        struct {
            int num_events;
            void *reserved;
            VstMidiEvent *events[VST2_MAX_EVENTS];
        } list;
        list.num_events = instance->event_count;
        list.reserved = NULL;
        for (int index = 0; index < instance->event_count; index++) {
            list.events[index] = &instance->events[index];
        }
        instance->effect->dispatcher(instance->effect, effProcessEvents, 0, 0, (VstEvents *)&list, 0);
        instance->event_count = 0;
    }

    if (instance->effect->numInputs > 0) {
        for (uint32_t frame = 0; frame < frames; frame++) {
            instance->input_left[frame] = input[frame * 2];
            instance->input_right[frame] = input[frame * 2 + 1];
        }
    } else {
        memset(instance->input_left, 0, frames * sizeof(float));
        memset(instance->input_right, 0, frames * sizeof(float));
    }
    memset(instance->output_left, 0, frames * sizeof(float));
    memset(instance->output_right, 0, frames * sizeof(float));

    float *inputs[2] = {instance->input_left, instance->input_right};
    float *outputs[2] = {instance->output_left, instance->output_right};
    if (instance->effect->processReplacing) {
        instance->effect->processReplacing(instance->effect, inputs, outputs, (int)frames);
    } else {
        instance->effect->process(instance->effect, inputs, outputs, (int)frames);
    }

    bool stereo = instance->effect->numOutputs > 1;
    for (uint32_t frame = 0; frame < frames; frame++) {
        output[frame * 2] = instance->output_left[frame];
        output[frame * 2 + 1] = stereo ? instance->output_right[frame] : instance->output_left[frame];
    }
    instance->sample_pos += frames;
    instance->time_info.samplePos = instance->sample_pos;
    return true;
}

static void vst2_note_on(plugin_instance_t *base, int16_t key, double velocity) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || instance->event_count >= VST2_MAX_EVENTS) return;
    VstMidiEvent *event = &instance->events[instance->event_count++];
    memset(event, 0, sizeof(*event));
    event->type = kVstMidiType;
    event->byteSize = sizeof(VstMidiEvent);
    event->midiData[0] = (char)0x90;
    event->midiData[1] = (char)(uint8_t)key;
    double scaled = velocity;
    if (scaled < 0.0) scaled = 0.0;
    if (scaled > 1.0) scaled = 1.0;
    event->midiData[2] = (char)(uint8_t)(scaled * 127.0);
}

static void vst2_note_off(plugin_instance_t *base, int16_t key) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || instance->event_count >= VST2_MAX_EVENTS) return;
    VstMidiEvent *event = &instance->events[instance->event_count++];
    memset(event, 0, sizeof(*event));
    event->type = kVstMidiType;
    event->byteSize = sizeof(VstMidiEvent);
    event->midiData[0] = (char)0x80;
    event->midiData[1] = (char)(uint8_t)key;
    event->midiData[2] = 0;
}

static void vst2_set_param(plugin_instance_t *base, uint32_t id, double value) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect || !instance->effect->setParameter) return;
    double scaled = value;
    if (scaled < 0.0) scaled = 0.0;
    if (scaled > 1.0) scaled = 1.0;
    instance->effect->setParameter(instance->effect, (int)id, (float)scaled);
}

static uint32_t vst2_param_count(plugin_instance_t *base) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect || instance->effect->numParams <= 0) return 0;
    return (uint32_t)instance->effect->numParams;
}

static bool vst2_param_info(plugin_instance_t *base, uint32_t index, plugin_param_info_t *info) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect || !info) return false;
    AEffect *effect = instance->effect;
    if (index >= (uint32_t)effect->numParams) return false;

    memset(info, 0, sizeof(*info));
    info->id = index;
    info->flags = PLUGIN_PARAM_AUTOMATABLE;
    info->min_value = 0.0;
    info->max_value = 1.0;

    double value = effect->getParameter ? (double)effect->getParameter(effect, (int)index) : 0.0;
    if (value < 0.0) value = 0.0;
    if (value > 1.0) value = 1.0;
    info->value = value;
    info->default_value = value;

    char buffer[PLUGIN_PARAM_NAME_MAX] = {0};
    if (effect->dispatcher) {
        effect->dispatcher(effect, effGetParamName, (int)index, 0, buffer, 0.0f);
        if (buffer[0]) {
            snprintf(info->name, sizeof(info->name), "%s", buffer);
        } else {
            snprintf(info->name, sizeof(info->name), "Parameter %u", index + 1);
        }
        char display[PLUGIN_PARAM_TEXT_MAX] = {0};
        effect->dispatcher(effect, VST2_EFF_GET_PARAM_DISPLAY, (int)index, 0, display, 0.0f);
        snprintf(info->text, sizeof(info->text), "%s", display);
    }
    return true;
}

static bool vst2_has_audio_input(plugin_instance_t *base) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    return instance && instance->effect && instance->effect->numInputs > 0;
}

static bool vst2_gui_create(plugin_instance_t *base, unsigned long parent_window, uint32_t *width, uint32_t *height,
                            char *error, size_t error_size) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }
    if (!(instance->effect->flags & effFlagsHasEditor)) {
        set_error(error, error_size, "plugin has no editor");
        return false;
    }

    vst2_rect_t *rect = NULL;
    instance->effect->dispatcher(instance->effect, effEditGetRect, 0, 0, &rect, 0);
    uint32_t gui_width = rect && rect->right > rect->left ? (uint32_t)(rect->right - rect->left) : 800;
    uint32_t gui_height = rect && rect->bottom > rect->top ? (uint32_t)(rect->bottom - rect->top) : 600;

    if (!instance->effect->dispatcher(instance->effect, effEditOpen, 0, 0, (void *)(uintptr_t)parent_window, 0)) {
        set_error(error, error_size, "plugin editor failed to open");
        return false;
    }
    instance->gui_open = true;
    instance->effect->dispatcher(instance->effect, effEditIdle, 0, 0, NULL, 0);

    if (!rect) {
        rect = NULL;
        instance->effect->dispatcher(instance->effect, effEditGetRect, 0, 0, &rect, 0);
        if (rect && rect->right > rect->left) gui_width = (uint32_t)(rect->right - rect->left);
        if (rect && rect->bottom > rect->top) gui_height = (uint32_t)(rect->bottom - rect->top);
    }

    *width = gui_width;
    *height = gui_height;
    return true;
}

static void vst2_gui_destroy(plugin_instance_t *base) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect || !instance->gui_open) return;
    instance->effect->dispatcher(instance->effect, effEditClose, 0, 0, NULL, 0);
    instance->gui_open = false;
}

static bool vst2_save_state(plugin_instance_t *base, uint8_t **data, size_t *size, char *error,
                            size_t error_size) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect || !instance->effect->dispatcher) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }

    const int32_t indexes[] = {0, 1};
    for (size_t index = 0; index < sizeof(indexes) / sizeof(indexes[0]); index++) {
        void *chunk = NULL;
        intptr_t length = instance->effect->dispatcher(instance->effect, VST2_EFF_GET_CHUNK,
                                                       indexes[index], 0, &chunk, 0.0f);
        if (length <= 0 || !chunk) continue;
        uint8_t *copy = malloc((size_t)length + 1);
        if (!copy) {
            set_error(error, error_size, "out of memory");
            return false;
        }
        copy[0] = (uint8_t)indexes[index];
        memcpy(copy + 1, chunk, (size_t)length);
        *data = copy;
        *size = (size_t)length + 1;
        return true;
    }

    set_error(error, error_size, "plugin does not provide a state chunk");
    return false;
}

static bool vst2_load_state(plugin_instance_t *base, const uint8_t *data, size_t size, char *error,
                            size_t error_size) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect || !instance->effect->dispatcher) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }
    if (!data || size < 2) {
        set_error(error, error_size, "invalid state chunk");
        return false;
    }

    int32_t index = data[0];
    intptr_t result = instance->effect->dispatcher(instance->effect, VST2_EFF_SET_CHUNK, index, (intptr_t)(size - 1),
                                                   (void *)(data + 1), 0.0f);
    if (!result) {
        set_error(error, error_size, "plugin rejected its state chunk");
        return false;
    }
    return true;
}

static void vst2_main_thread_tick(plugin_instance_t *base) {
    vst2_instance_t *instance = (vst2_instance_t *)base;
    if (!instance || !instance->effect) return;
    if (instance->gui_open) {
        instance->effect->dispatcher(instance->effect, effEditIdle, 0, 0, NULL, 0);
    } else if (instance->need_idle) {
        instance->effect->dispatcher(instance->effect, effIdle, 0, 0, NULL, 0);
    }
}

static const plugin_format_t vst2_plugin_format = {
    .name = "vst2",
    .load = vst2_load,
    .destroy = vst2_destroy,
    .activate = vst2_activate,
    .start = vst2_start,
    .stop = vst2_stop,
    .deactivate = vst2_deactivate,
    .process = vst2_process,
    .note_on = vst2_note_on,
    .note_off = vst2_note_off,
    .set_param = vst2_set_param,
    .has_audio_input = vst2_has_audio_input,
    .gui_create = vst2_gui_create,
    .gui_destroy = vst2_gui_destroy,
    .main_thread_tick = vst2_main_thread_tick,
    .param_count = vst2_param_count,
    .param_info = vst2_param_info,
    .save_state = vst2_save_state,
    .load_state = vst2_load_state,
};

const plugin_format_t *vst2_format(void) {
    return &vst2_plugin_format;
}
