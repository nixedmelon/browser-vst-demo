#include "format.h"

#include "clap.h"
#include "vst2.h"
#include "vst3.h"

#include <string.h>

const plugin_format_t *format_for(const char *name) {
    if (!name) return NULL;
    if (strcmp(name, "clap") == 0) return clap_format();
    if (strcmp(name, "vst2") == 0) return vst2_format();
    if (strcmp(name, "vst3") == 0) return vst3_format();
    return NULL;
}
