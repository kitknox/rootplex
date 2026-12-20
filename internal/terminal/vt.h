#pragma once

#include <ghostty/vt.h>

GhosttyResult rp_configure(GhosttyTerminal, uintptr_t);
GhosttyResult rp_decode(GhosttyTerminal*, const uint8_t*, size_t);
GhosttyResult rp_format(GhosttyTerminal, GhosttyFormatterFormat, bool, bool,
                        GhosttyFormatterExtras, const GhosttySelection*, uint8_t**, size_t*);
bool rp_mode(GhosttyTerminal, uint16_t, bool);
int rp_last_text_row(GhosttyTerminal, int);
