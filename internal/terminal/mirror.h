#pragma once
#include "vt.h"

typedef struct {
    size_t offset, length;
    uint16_t y;
} rp_painted_row;

typedef struct {
    GhosttyRenderState state;
    GhosttyRenderStateRowIterator it;
    GhosttyRenderStateRowCells cells;
    GhosttyBuffer output;
    rp_painted_row *changed;
    size_t count, history;
    uint16_t cols, rows, cursor_x, cursor_y;
    bool cursor_visible, mouse, paste, reverse;
} rp_screen;

rp_screen *rp_screen_new(void);
void rp_screen_free(rp_screen *s);
GhosttyResult rp_paint(rp_screen *s, GhosttyTerminal t, size_t scroll);
GhosttyResult rp_selection_text(GhosttyTerminal t, uint16_t x1, uint32_t y1, uint16_t x2, uint32_t y2,
                                uint8_t **out, size_t *len);
