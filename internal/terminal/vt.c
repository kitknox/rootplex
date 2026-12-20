#include "vt.h"
#include "_cgo_export.h"
#include <string.h>

// All callbacks are synchronous, on the thread holding Terminal.mu.
// Userdata is an opaque runtime/cgo.Handle, never a retained Go pointer.
static void reply(GhosttyTerminal t, void *p, const uint8_t *s, size_t n) {
    rp_reply((uintptr_t)p, (uint8_t *)s, n);
}

static void bell(GhosttyTerminal t, void *p) {
    rp_simple((uintptr_t)p, GHOSTTY_TERMINAL_OPT_BELL);
}

static void title(GhosttyTerminal t, void *p) {
    rp_simple((uintptr_t)p, GHOSTTY_TERMINAL_OPT_TITLE_CHANGED);
}

static void pwd(GhosttyTerminal t, void *p) {
    rp_simple((uintptr_t)p, GHOSTTY_TERMINAL_OPT_PWD_CHANGED);
}

static void reset(GhosttyTerminal t, void *p) {
    rp_simple((uintptr_t)p, GHOSTTY_TERMINAL_OPT_RESET);
}

static void notify(GhosttyTerminal t, void *p, const GhosttyTerminalDesktopNotification *n) {
    rp_notification((uintptr_t)p, n->title, n->body);
}

static void clipboard(GhosttyTerminal t, void *p, const GhosttyClipboardWrite *w) {
    GhosttyClipboardWriteReply response = {
        .size = sizeof(response),
        .result = GHOSTTY_CLIPBOARD_WRITE_RESULT_UNSUPPORTED,
    };
    for (size_t i = 0; i < w->contents_len; i++) {
        GhosttyClipboardContent c = w->contents[i];
        if (!c.mime.len || (c.mime.len >= 10 && !memcmp(c.mime.ptr, "text/plain", 10))) {
            rp_clipboard((uintptr_t)p, c.data);
            response.result = GHOSTTY_CLIPBOARD_WRITE_RESULT_SUCCESS;
            break;
        }
    }
    if (w->reply) w->reply(w, &response);
}

static void progress(GhosttyTerminal t, void *p, const GhosttyTerminalProgressReport *r) {
    rp_progress((uintptr_t)p, r->state, r->progress);
}

static void status(GhosttyTerminal t, void *p, const GhosttyTerminalProgramStatus *r) {
    rp_status((uintptr_t)p, *r);
}

static void prompt(GhosttyTerminal t, void *p, const GhosttyTerminalSemanticPrompt *r) {
    if (r->kind == GHOSTTY_SEMANTIC_PROMPT_PROMPT_START &&
        r->prompt_kind == GHOSTTY_SEMANTIC_PROMPT_PROMPT_PRIMARY)
        rp_simple((uintptr_t)p, GHOSTTY_TERMINAL_OPT_SEMANTIC_PROMPT);
}

static void unknown(GhosttyTerminal t, void *p, const GhosttyTerminalUnknownSequence *r) {
    if (r->tag == GHOSTTY_TERMINAL_UNKNOWN_SEQUENCE_OSC && !r->value.osc.truncated)
        rp_osc((uintptr_t)p, r->value.osc.content);
}

static bool scheme(GhosttyTerminal t, void *p, GhosttyColorScheme *out) {
    *out = rp_light((uintptr_t)p) ? GHOSTTY_COLOR_SCHEME_LIGHT : GHOSTTY_COLOR_SCHEME_DARK;
    return true;
}

static bool geometry(GhosttyTerminal t, void *p, GhosttySizeReportSize *out) {
    *out = rp_geometry((uintptr_t)p);
    return true;
}

static bool attributes(GhosttyTerminal t, void *p, GhosttyDeviceAttributes *out) {
    *out = (GhosttyDeviceAttributes){
        .primary = {
            .conformance_level = GHOSTTY_DA_CONFORMANCE_VT220,
            .features = {GHOSTTY_DA_FEATURE_SELECTIVE_ERASE, GHOSTTY_DA_FEATURE_ANSI_COLOR,
                         GHOSTTY_DA_FEATURE_CLIPBOARD},
            .num_features = 3
        },
        .secondary = {.device_type = GHOSTTY_DA_DEVICE_TYPE_VT220},
    };
    return true;
}

GhosttyResult rp_configure(GhosttyTerminal t, uintptr_t handle) {
    size_t scrollback = 16 * 1024 * 1024, continuation = 65 * 1024 * 1024, osc = 65536;
    uint64_t images = 64 * 1024 * 1024;
#define SET(opt, value) do {                                                 \
    GhosttyResult r = ghostty_terminal_set(t, GHOSTTY_TERMINAL_OPT_##opt,    \
                                            (const void *)(value));           \
    if (r != GHOSTTY_SUCCESS) return r;                                       \
} while (0)
    SET(USERDATA, handle);
    SET(SCROLLBACK_MAX_BYTES, &scrollback);
    SET(CONTINUATION_MAX_BYTES, &continuation);
    SET(KITTY_IMAGE_STORAGE_LIMIT, &images);
    SET(UNKNOWN_MAX_BYTES, &osc);
    SET(BELL, bell);
    SET(WRITE_PTY, reply);
    SET(COLOR_SCHEME, scheme);
    SET(DEVICE_ATTRIBUTES, attributes);
    SET(SIZE, geometry);
    SET(CLIPBOARD_WRITE, clipboard);
    SET(TITLE_CHANGED, title);
    SET(PWD_CHANGED, pwd);
    SET(DESKTOP_NOTIFICATION, notify);
    SET(PROGRESS_REPORT, progress);
    SET(PROGRAM_STATUS, status);
    SET(SEMANTIC_PROMPT, prompt);
    SET(UNKNOWN_SEQUENCE, unknown);
    SET(RESET, reset);
#undef SET
    return GHOSTTY_SUCCESS;
}

GhosttyResult rp_decode(GhosttyTerminal *out, const uint8_t *bytes, size_t n) {
    GhosttySnapshotDecoder d = NULL;
    GhosttyResult r = ghostty_snapshot_decoder_new_buf(NULL, &d, bytes, n);
    if (r != GHOSTTY_SUCCESS) return r;
    const bool retain = true;
    r = ghostty_snapshot_decoder_set(d, GHOSTTY_SNAPSHOT_DECODER_OPT_RETAIN_CONTINUATION, &retain);
    if (r == GHOSTTY_SUCCESS) r = ghostty_snapshot_decoder_decode(d, out);
    ghostty_snapshot_decoder_free(d);
    return r;
}

GhosttyResult rp_format(GhosttyTerminal t, GhosttyFormatterFormat format, bool trim, bool unwrap,
                        GhosttyFormatterExtras extras, const GhosttySelection *area, uint8_t **out, size_t *len) {
    GhosttyFormatter f = NULL;
    GhosttyResult r = ghostty_formatter_terminal_new(NULL, &f, t);
    if (r != GHOSTTY_SUCCESS) return r;
    ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_EMIT, &format);
    ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_TRIM, &trim);
    ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_UNWRAP, &unwrap);
    ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_EXTRAS, &extras);
    if (area) {
        r = ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_SELECTION, area);
        if (r != GHOSTTY_SUCCESS) {
            ghostty_formatter_free(f);
            return r;
        }
    }
    r = ghostty_formatter_format_alloc(f, NULL, out, len);
    ghostty_formatter_free(f);
    return r;
}

bool rp_mode(GhosttyTerminal t, uint16_t n, bool ansi) {
    GhosttyTerminalModeConfig cfg = {.mode = ghostty_mode_new(n, ansi)};
    return ghostty_terminal_get(t, GHOSTTY_TERMINAL_DATA_MODE, &cfg) == GHOSTTY_SUCCESS && cfg.value;
}

// Return the last one-based text row, or the bottom row on error.
// END finds the last row with text. It leaves the selection unchanged on
// an empty screen, and may land in scrollback if the active grid is blank.
int rp_last_text_row(GhosttyTerminal term, int rows) {
    GhosttyPoint top = {.tag = GHOSTTY_POINT_TAG_ACTIVE};
    GhosttySelection sel = {0};
    if (ghostty_terminal_grid_ref(term, top, &sel.start) != GHOSTTY_SUCCESS) return rows;
    sel.end = sel.start;
    if (ghostty_terminal_selection_adjust(term, &sel, GHOSTTY_SELECTION_ADJUST_END) != GHOSTTY_SUCCESS) return rows;
    GhosttyPointCoordinate pos;
    GhosttyResult result = ghostty_terminal_point_from_grid_ref(term, &sel.end, GHOSTTY_POINT_TAG_ACTIVE, &pos);
    if (result == GHOSTTY_NO_VALUE) return 0;
    if (result != GHOSTTY_SUCCESS) return rows;
    // On a one-column grid END can stay at the origin even with text.
    if (pos.x == 0 && pos.y == 0) {
        GhosttyCell cell;
        bool text = false;
        if (ghostty_grid_ref_cell(&sel.end, &cell) != GHOSTTY_SUCCESS ||
            ghostty_cell_get(cell, GHOSTTY_CELL_DATA_HAS_TEXT, &text) != GHOSTTY_SUCCESS) return rows;
        if (!text) return 0;
    }
    return pos.y + 1;
}
