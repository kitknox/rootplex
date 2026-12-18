// Only the simulator pane process loads Xcode's private frameworks.
// One device per process. Calls are serialized by the pane event loop.
#import "native_darwin.h"
#import <Foundation/Foundation.h>
#import <CoreImage/CoreImage.h>
#import <IOSurface/IOSurface.h>
#import <dlfcn.h>

@protocol SimulatorAPI
+ (id)sharedServiceContextForDeveloperDir:(NSString *)dir error:(NSError **)error;
- (id)defaultDeviceSetWithError:(NSError **)error;
- (NSDictionary *)devicesByUDID;
- (id)io;
- (NSArray *)ioPorts;
- (id)descriptor;
- (id)screenProperties;
- (unsigned)screenID;
- (id)uniqueId;
- (unsigned)uiOrientation;
- (IOSurface *)framebufferSurface;
- (id)initWithDevice:(id)device error:(NSError **)error;
- (void)sendWithMessage:(void *)message freeWhenDone:(BOOL)freeMessage
        completionQueue:(dispatch_queue_t)queue completion:(void (^)(NSError *))completion;
- (BOOL)setHardwareKeyboardEnabled:(BOOL)enabled keyboardType:(unsigned char)type error:(NSError **)error;
- (BOOL)simulateMemoryWarningWithError:(NSError **)error;
@end

id simulatorDevice;
static id hid;
static CIContext *context;
static void *(*touch)(CGPoint *, CGPoint *, unsigned, unsigned, CGSize, unsigned);
static void *(*key)(unsigned, unsigned);
static void *(*button)(unsigned, unsigned, unsigned);
static char failure[512];

static const char *fail(NSString *message) {
    snprintf(failure, sizeof failure, "%s", (message ?: @"Simulator API unavailable").UTF8String);
    return failure;
}

const char *connectDevice(const char *developer, const char *udid) {
    @autoreleasepool { @try {
        NSString *dir = @(developer);
        if (!dlopen("/Library/Developer/PrivateFrameworks/CoreSimulator.framework/CoreSimulator", RTLD_NOW))
            return fail(@(dlerror()));
        NSString *path = [dir.stringByDeletingLastPathComponent stringByAppendingPathComponent:
                          @"SharedFrameworks/SimulatorKit.framework/SimulatorKit"];
        void *kit = dlopen(path.fileSystemRepresentation, RTLD_NOW);
        if (!kit) return fail(@(dlerror()));
        touch = dlsym(kit,"IndigoHIDMessageForMouseNSEvent");
        key = dlsym(kit,"IndigoHIDMessageForKeyboardArbitrary");
        button = dlsym(kit,"IndigoHIDMessageForButton");
        NSError *error = nil;
        id service = [NSClassFromString(@"SimServiceContext") sharedServiceContextForDeveloperDir:dir error:&error];
        id set = [service defaultDeviceSetWithError:&error];
        NSUUID *uuid = [[[NSUUID alloc] initWithUUIDString:@(udid)] autorelease];
        simulatorDevice = [[set devicesByUDID][uuid] retain];
        if (!simulatorDevice) return fail(error.localizedDescription ?: @"CoreSimulator device not found");
        context = [[CIContext contextWithOptions:@{kCIContextCacheIntermediates:@NO}] retain];
        return NULL;
    } @catch (NSException *ex) { return fail(ex.reason); } }
}

static id display(unsigned number) {
    for (id port in [[simulatorDevice io] ioPorts]) {
        id descriptor = [port descriptor];
        if ([descriptor conformsToProtocol:NSProtocolFromString(@"SimScreen")] &&
            [[descriptor screenProperties] screenID] == number) return descriptor;
    }
    return nil;
}

Screen inspectScreen(unsigned number) {
    @autoreleasepool { @try {
        id descriptor = display(number);
        IOSurface *surface = [descriptor framebufferSurface];
        if (surface) {
            id props = [descriptor screenProperties];
            unsigned orientation = [props uiOrientation];
            Screen screen = {number, orientation, (unsigned)surface.width, (unsigned)surface.height,
                            surface.seed, surface.surfaceID, {0}};
            NSString *uuid = [[props uniqueId] description];
            if (uuid.length == 36) strlcpy(screen.uuid,uuid.UTF8String,sizeof screen.uuid);
            return screen;
        }
    } @catch (NSException *ex) { fail(ex.reason); } }
    return (Screen){0};
}

void *captureScreen(Screen screen, int width, int height, size_t *length, int x, int y, int w, int h) {
    @autoreleasepool { @try {
        IOSurface *surface = [display(screen.idNumber) framebufferSurface];
        if (!surface || surface.surfaceID != screen.surface) return NULL;
        CIImage *image = [CIImage imageWithIOSurface:(IOSurfaceRef)surface];
        int orientation[] = {1,1,3,6,8};
        if (screen.orientation <= 4) image = [image imageByApplyingOrientation:orientation[screen.orientation]];
        if (w > 0) {
            CGRect crop = CGRectMake(x,image.extent.size.height-y-h,w,h);
            image = [[image imageByCroppingToRect:crop] imageByApplyingTransform:CGAffineTransformMakeTranslation(-x,-crop.origin.y)];
        }
        CGSize size = image.extent.size;
        image = [image imageByApplyingTransform:CGAffineTransformMakeScale(width/size.width,height/size.height)];
        CGColorSpaceRef rgb = CGColorSpaceCreateWithName(kCGColorSpaceSRGB);
        NSData *png = [context PNGRepresentationOfImage:image format:kCIFormatRGBA8 colorSpace:rgb options:@{}];
        CGColorSpaceRelease(rgb);
        if (!png.length) return NULL;
        *length = png.length;
        void *result = malloc(*length);
        if (result) memcpy(result,png.bytes,*length);
        return result;
    } @catch (NSException *ex) { fail(ex.reason); return NULL; } }
}

const char *inputEvent(int kind, int code, int direction, double x, double y, int edge, double x2, double y2) {
    @autoreleasepool { @try {
        if (!hid) {
            NSError *error = nil;
            hid = [[NSClassFromString(@"SimulatorKit.SimDeviceLegacyHIDClient") alloc]
                   initWithDevice:simulatorDevice error:&error];
            if (!hid) return fail(error.localizedDescription ?: @"SimulatorKit HID unavailable");
        }
        CGPoint point = CGPointMake(x,y), second = CGPointMake(x2,y2);
        void *msg = NULL;
        if (kind == 0 && touch) msg = touch(&point,x2 < 0 ? NULL : &second,code,direction,CGSizeMake(1,1),edge);
        if (kind == 1 && key) msg = key(code,direction);
        if (kind == 2 && button) msg = button(code,direction,0x33);
        if (!msg) return "Unsupported SimulatorKit input event";
        dispatch_semaphore_t done = dispatch_semaphore_create(0);
        __block NSString *reason = nil;
        [hid sendWithMessage:msg freeWhenDone:YES completionQueue:dispatch_get_global_queue(0,0)
                  completion:^(NSError *error) {
            reason = [error.localizedDescription copy];
            dispatch_semaphore_signal(done);
        }];
        long timedOut = dispatch_semaphore_wait(done,dispatch_time(DISPATCH_TIME_NOW,NSEC_PER_SEC));
        dispatch_release(done);
        if (timedOut) return "Simulator input timed out";
        return reason ? fail([reason autorelease]) : NULL;
    } @catch (NSException *ex) { return fail(ex.reason); } }
}

const char *configureDevice(int keyboard) {
    @autoreleasepool { @try {
        NSError *error = nil;
        BOOL ok = keyboard < 0 ? [simulatorDevice simulateMemoryWarningWithError:&error]
            : [simulatorDevice setHardwareKeyboardEnabled:keyboard != 0 keyboardType:0 error:&error];
        return ok ? NULL : fail(error.localizedDescription);
    } @catch (NSException *ex) { return fail(ex.reason); } }
}
