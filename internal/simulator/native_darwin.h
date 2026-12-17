#include <stdlib.h>
typedef struct {
    unsigned idNumber, orientation, width, height;
    unsigned seed, surface;
    char uuid[37];
} Screen;
const char *connectDevice(const char *developer, const char *udid);
Screen inspectScreen(unsigned number);
void *captureScreen(Screen screen, int width, int height, size_t *length);
const char *inputEvent(int kind, int code, int direction, double x, double y, int edge);
