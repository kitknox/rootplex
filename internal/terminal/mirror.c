#include "mirror.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

// Retain the render state and scratch allocations across frames. All VT cell
// queries run in C, with one call from Go to collect every changed row.
rp_screen *rp_screen_new(void) {
    rp_screen *s = calloc(1, sizeof(*s));
    if (s && (ghostty_render_state_new(NULL, &s->state) != GHOSTTY_SUCCESS ||
              ghostty_render_state_row_iterator_new(NULL, &s->it) != GHOSTTY_SUCCESS ||
              ghostty_render_state_row_cells_new(NULL, &s->cells) != GHOSTTY_SUCCESS)) {
        rp_screen_free(s);
        return NULL;
    }
    return s;
}

void rp_screen_free(rp_screen *s) {
    if (!s) return;
    ghostty_render_state_row_cells_free(s->cells);
    ghostty_render_state_row_iterator_free(s->it);
    ghostty_render_state_free(s->state);
    free(s->changed);
    free(s->output.ptr);
    free(s);
}

#define TRY(call) do { GhosttyResult r = (call); if (r != GHOSTTY_SUCCESS) return r; } while (0)
#define CELL(name, out) ghostty_render_state_row_cells_get(s->cells, GHOSTTY_RENDER_STATE_ROW_CELLS_DATA_##name, out)

GhosttyResult rp_selection_text(GhosttyTerminal t, uint16_t x1, uint32_t y1, uint16_t x2, uint32_t y2,
                                uint8_t **out, size_t *len) {
    GhosttySelection selection = {0};
    GhosttyPoint start = {.tag = GHOSTTY_POINT_TAG_SCREEN, .value.coordinate = {.x = x1, .y = y1}};
    GhosttyPoint end = {.tag = GHOSTTY_POINT_TAG_SCREEN, .value.coordinate = {.x = x2, .y = y2}};
    TRY(ghostty_terminal_grid_ref(t, start, &selection.start));
    TRY(ghostty_terminal_grid_ref(t, end, &selection.end));

    // The formatter defaults to trimmed plain text. Join only soft wraps.
    GhosttyFormatter f = NULL;
    TRY(ghostty_formatter_terminal_new(NULL, &f, t));
    const bool unwrap = true;
    GhosttyResult r = ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_SELECTION, &selection);
    if (r == GHOSTTY_SUCCESS) r = ghostty_formatter_set(f, GHOSTTY_FORMATTER_OPT_UNWRAP, &unwrap);
    if (r == GHOSTTY_SUCCESS) r = ghostty_formatter_format_alloc(f, NULL, out, len);
    ghostty_formatter_free(f);
    return r;
}

static GhosttyResult reserve(GhosttyBuffer *buf, size_t n) {
    if (buf->cap - buf->len >= n) return GHOSTTY_SUCCESS;
    const size_t limit = 128 * 1024 * 1024;
    if (n > limit - buf->len) return GHOSTTY_LIMIT_EXCEEDED;
    size_t cap = buf->cap ? buf->cap : 4096;
    while (cap < buf->len + n) cap *= 2;
    uint8_t *p = realloc(buf->ptr, cap);
    if (!p) return GHOSTTY_OUT_OF_MEMORY;
    buf->ptr = p;
    buf->cap = cap;
    return GHOSTTY_SUCCESS;
}

static size_t color(char *p, unsigned target, GhosttyStyleColor c, const GhosttyColorRgb *palette) {
    if (c.tag == GHOSTTY_STYLE_COLOR_NONE) return 0;
    GhosttyColorRgb rgb = c.tag == GHOSTTY_STYLE_COLOR_PALETTE ? palette[c.value.palette] : c.value.rgb;
    return snprintf(p, 20, ";%u;2;%u;%u;%u", target, rgb.r, rgb.g, rgb.b);
}

// Emit only numeric SGR parameters generated here. Neither original control
// sequences nor untrusted hyperlink destinations are copied to the outer TTY.
static GhosttyResult style_change(GhosttyBuffer *out, GhosttyStyle st, const GhosttyColorRgb *palette) {
    // At most 8 flag parameters, 1 underline and 3 RGB values.
    TRY(reserve(out, 128));
    char *start = (char *)(out->ptr + out->len);
    char *p = start;
    *p++ = 27;
    *p++ = '[';
    *p++ = '0';
    const unsigned params[] = {1, 3, 2, 5, 7, 8, 9, 53};
    for (unsigned i = 0; i < 8; i++)
        if (st.flags & (1u << i)) p += snprintf(p, 4, ";%u", params[i]);
    int ul = GHOSTTY_STYLE_UNDERLINE(st);
    if (ul) p += snprintf(p, 5, ";4:%d", ul);
    p += color(p, 38, st.fg_color, palette);
    p += color(p, 48, st.bg_color, palette);
    p += color(p, 58, st.underline_color, palette);
    *p++ = 'm';
    out->len += (size_t)(p - start);
    return GHOSTTY_SUCCESS;
}

// Ghostty returns valid UTF-8. Filter C0, DEL, C1 and Unicode line separators
// even for text restored directly from a remote snapshot.
static size_t safe_text(uint8_t *p, size_t n) {
    size_t end = 0;
    for (size_t i = 0; i < n; i++) {
        uint8_t c = p[i];
        if (c < 0x20 || c == 0x7f) c = ' ';
        else if (c == 0xc2 && i+1 < n && p[i+1] <= 0x9f) {
            c = ' ';
            i++;
        } else if (c == 0xe2 && i+2 < n && p[i+1] == 0x80 &&
                   (p[i+2] == 0xa8 || p[i+2] == 0xa9)) {
            c = ' ';
            i += 2;
        }
        p[end++] = c;
    }
    return end;
}

static GhosttyResult paint_row(rp_screen *s, const GhosttyColorRgb *palette) {
    GhosttyBuffer *out = &s->output;
    GhosttyStyle previous = {0};
    TRY(ghostty_render_state_row_get(s->it, GHOSTTY_RENDER_STATE_ROW_DATA_CELLS, &s->cells));
    while (ghostty_render_state_row_cells_next(s->cells)) {
        GhosttyCell cell;
        GhosttyCellWide width;
        TRY(CELL(RAW, &cell));
        TRY(ghostty_cell_get(cell, GHOSTTY_CELL_DATA_WIDE, &width));
        if (width == GHOSTTY_CELL_WIDE_SPACER_TAIL) continue;

        GhosttyStyle st;
        TRY(CELL(STYLE, &st));
        if (s->reverse) st.flags ^= GHOSTTY_STYLE_FLAG_INVERSE;
        // A run of erased cells can hold its background in the cell data
        // without any associated style.
        if (st.bg_color.tag == GHOSTTY_STYLE_COLOR_NONE &&
            CELL(BG_COLOR, &st.bg_color.value.rgb) == GHOSTTY_SUCCESS)
            st.bg_color.tag = GHOSTTY_STYLE_COLOR_RGB;
        if (memcmp(&st, &previous, sizeof(st)) != 0) {
            TRY(style_change(out, st, palette));
            previous = st;
        }

        TRY(reserve(out, 16));
        GhosttyBuffer text = {.ptr = out->ptr + out->len, .cap = out->cap - out->len};
        GhosttyResult result = CELL(GRAPHEMES_UTF8, &text);
        if (result == GHOSTTY_OUT_OF_SPACE) {
            TRY(reserve(out, text.len));
            text.ptr = out->ptr + out->len;
            text.cap = out->cap - out->len;
            result = CELL(GRAPHEMES_UTF8, &text);
        }
        if (result != GHOSTTY_SUCCESS) return result;
        if (text.len == 0 || width == GHOSTTY_CELL_WIDE_SPACER_HEAD) out->ptr[out->len++] = ' ';
        else out->len += safe_text(text.ptr, text.len);
    }
    if (!ghostty_style_is_default(&previous)) TRY(style_change(out, (GhosttyStyle){0}, palette));
    return GHOSTTY_SUCCESS;
}

GhosttyResult rp_paint(rp_screen *s, GhosttyTerminal t, size_t scroll) {
    GhosttyTerminalScrollbar bar;
    TRY(ghostty_terminal_get(t, GHOSTTY_TERMINAL_DATA_SCROLLBAR, &bar));
    s->history = bar.total > bar.len ? bar.total - bar.len : 0;
    size_t top = s->history > scroll ? s->history - scroll : 0;
    if (bar.offset != top) {
        GhosttyTerminalScrollViewport view = {
            .tag = scroll ? GHOSTTY_TERMINAL_SCROLL_VIEWPORT_ROW : GHOSTTY_TERMINAL_SCROLL_VIEWPORT_BOTTOM,
            .value.row = top
        };
        TRY(ghostty_terminal_scroll_viewport(t, view));
    }
    TRY(ghostty_render_state_update(s->state, t));
    GhosttyRenderStateCursor cursor = GHOSTTY_INIT_SIZED(GhosttyRenderStateCursor);
    GhosttyRenderStateColors colors = GHOSTTY_INIT_SIZED(GhosttyRenderStateColors);
    TRY(ghostty_render_state_get(s->state, GHOSTTY_RENDER_STATE_DATA_CURSOR, &cursor));
    TRY(ghostty_render_state_get(s->state, GHOSTTY_RENDER_STATE_DATA_COLORS, &colors));
    s->cursor_visible = cursor.viewport_has_value && cursor.visible && top == s->history;
    s->cursor_x = cursor.viewport_has_value ? cursor.viewport_x : 0;
    s->cursor_y = cursor.viewport_has_value ? cursor.viewport_y : 0;
    TRY(ghostty_terminal_get(t, GHOSTTY_TERMINAL_DATA_MOUSE_TRACKING, &s->mouse));
    s->paste = rp_mode(t, 2004, false);
    bool reverse = rp_mode(t, 5, false);
    TRY(ghostty_render_state_get(s->state, GHOSTTY_RENDER_STATE_DATA_COLS, &s->cols));
    uint16_t rows;
    TRY(ghostty_render_state_get(s->state, GHOSTTY_RENDER_STATE_DATA_ROWS, &rows));
    bool full = s->rows != rows || s->reverse != reverse;
    if (s->rows != rows) {
        rp_painted_row *p = realloc(s->changed, sizeof(*p) * rows);
        if (!p) return GHOSTTY_OUT_OF_MEMORY;
        s->changed = p;
        s->rows = rows;
    }
    s->reverse = reverse;
    s->count = s->output.len = 0;
    TRY(ghostty_render_state_get(s->state, GHOSTTY_RENDER_STATE_DATA_ROW_ITERATOR, &s->it));
    uint16_t y = 0;
    while (full ? ghostty_render_state_row_iterator_next(s->it) :
                  ghostty_render_state_row_iterator_next_dirty(s->it, &y)) {
        if (y >= rows || s->count >= rows) return GHOSTTY_INVALID_VALUE;
        size_t start = s->output.len;
        TRY(paint_row(s, colors.palette));
        s->changed[s->count++] = (rp_painted_row){start, s->output.len - start, y};
        if (full) y++;
    }
    return ghostty_render_state_clean(s->state);
}
