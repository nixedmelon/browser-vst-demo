#ifndef VST_DEMO_FORMAT_H
#define VST_DEMO_FORMAT_H

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

#define VST_DEMO_MAX_FRAMES 1024
#define VST_DEMO_BLOCK_FRAMES 480

#define PLUGIN_PARAM_AUTOMATABLE (1u << 0)
#define PLUGIN_PARAM_READ_ONLY (1u << 1)
#define PLUGIN_PARAM_HIDDEN (1u << 2)
#define PLUGIN_PARAM_STEPPED (1u << 3)
#define PLUGIN_PARAM_ENUM (1u << 4)
#define PLUGIN_PARAM_BYPASS (1u << 5)

#define PLUGIN_PARAM_NAME_MAX 256
#define PLUGIN_PARAM_MODULE_MAX 256
#define PLUGIN_PARAM_TEXT_MAX 256

typedef struct plugin_instance plugin_instance_t;

typedef struct plugin_param_info {
    uint32_t id;
    uint32_t flags;
    uint32_t step_count;
    double min_value;
    double max_value;
    double default_value;
    double value;
    char name[PLUGIN_PARAM_NAME_MAX];
    char module[PLUGIN_PARAM_MODULE_MAX];
    char text[PLUGIN_PARAM_TEXT_MAX];
} plugin_param_info_t;

typedef void (*plugin_gui_resize_fn)(void *data, uint32_t width, uint32_t height);

typedef struct plugin_format {
    const char *name;
    plugin_instance_t *(*load)(const char *plugin_path, const char *plugin_id, char *error, size_t error_size);
    void (*destroy)(plugin_instance_t *instance);
    bool (*activate)(plugin_instance_t *instance, double sample_rate, uint32_t max_frames, char *error, size_t error_size);
    bool (*start)(plugin_instance_t *instance, char *error, size_t error_size);
    void (*stop)(plugin_instance_t *instance);
    void (*deactivate)(plugin_instance_t *instance);
    bool (*process)(plugin_instance_t *instance, const float *input, float *output, uint32_t frames, char *error, size_t error_size);
    void (*note_on)(plugin_instance_t *instance, int16_t key, double velocity);
    void (*note_off)(plugin_instance_t *instance, int16_t key);
    void (*set_param)(plugin_instance_t *instance, uint32_t id, double value);
    bool (*has_audio_input)(plugin_instance_t *instance);
    bool (*gui_create)(plugin_instance_t *instance, unsigned long parent_window, uint32_t *width, uint32_t *height,
                       char *error, size_t error_size);
    void (*gui_destroy)(plugin_instance_t *instance);
    void (*main_thread_tick)(plugin_instance_t *instance);
    void (*set_gui_resize_callback)(plugin_instance_t *instance, plugin_gui_resize_fn callback, void *data);
    void (*request_redraw)(plugin_instance_t *instance);
    uint32_t (*param_count)(plugin_instance_t *instance);
    bool (*param_info)(plugin_instance_t *instance, uint32_t index, plugin_param_info_t *info);
    bool (*save_state)(plugin_instance_t *instance, uint8_t **data, size_t *size, char *error, size_t error_size);
    bool (*load_state)(plugin_instance_t *instance, const uint8_t *data, size_t size, char *error, size_t error_size);
} plugin_format_t;

const plugin_format_t *format_for(const char *name);

#endif
