#pragma once

#include "snip_core.h"

/* Keep CLI command payloads binary compatible with upstream. Host-only
 * shortcuts are configurable and participate in normal registration. */
enum {
    SNIPLINK_HISTORY = SNIP_HOTKEY_COUNT,
    SNIPLINK_HOTKEY_COUNT
};
typedef enum { SYNC_BACKGROUND, SYNC_OPEN, SYNC_HISTORY } sync_action_t;
