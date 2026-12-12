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
