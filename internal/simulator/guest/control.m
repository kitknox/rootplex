// Runs only inside an iOS simulator via simctl spawn. Device Hub's
// hinge controls use vendor events on the guest HID bus.
// Protocol reference: https://github.com/artemnovichkov/hinge
#import <Foundation/Foundation.h>
#import <CoreMotion/CoreMotion.h>
#import <mach/mach_time.h>
#import <dlfcn.h>
#import <unistd.h>
#import <notify.h>

@protocol AngleSensor
+ (BOOL)isAvailable;
- (void)startAngleUpdatesToQueue:(NSOperationQueue *)queue handler:(void (^)(id))callback;
- (void)stopAngleUpdates;
@end

static BOOL sendControl(NSString *source, NSString *kind, id value) {
    void *io = dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", RTLD_NOW);
    if (!io) return NO;
    CFDataRef (*encode)(CFTypeRef, int) = dlsym(io, "IOCFSerialize");
    CFTypeRef (*connect)(void *, int, void *) = dlsym(io, "IOHIDEventSystemClientCreateWithType");
    CFTypeRef (*create)(void *, uint64_t, int, int, int, const void *, CFIndex, int) =
        dlsym(io, "IOHIDEventCreateVendorDefinedEvent");
    void (*send)(CFTypeRef, CFTypeRef) = dlsym(io, "IOHIDEventSystemClientDispatchEvent");
    if (!encode || !connect || !create || !send) return NO;
    NSDictionary *command = @{@"source":source, @"type":kind, @"value":value,
                              @"provider":@"com.apple.Virtualization.VirtualMachines"};
    NSData *data = CFBridgingRelease(encode((__bridge CFTypeRef)command, 1));
    CFTypeRef channel = connect(NULL, 4, NULL);
    if (!channel || !data) return NO;
    CFTypeRef event = create(NULL, mach_absolute_time(), 0xff61, 0x5b, 0, data.bytes, data.length, 0);
    if (!event) return NO;
    send(channel, event);
    usleep(30000);
    CFRelease(event);
    CFRelease(channel);
    return YES;
}

// Duo routes the side button through its guest consumer control service.
@protocol VirtualInput
- (void)setDelegate:(id)value;
- (void)setDispatchQueue:(dispatch_queue_t)queue;
- (void)activate;
- (void)cancel;
- (BOOL)dispatchEvent:(id)event;
@end

@interface SideButton : NSObject
@end
@implementation SideButton
- (id)propertyForKey:(NSString *)key forService:(id)sender {
    return @{@"PrimaryUsagePage":@11, @"PrimaryUsage":@1, @"Built-In":@YES,
             @"Transport":@"CoreDevice", @"Product":@"rootplex simulator controls",
             @"DeviceUsagePairs":@[@{@"DeviceUsagePage":@11,@"DeviceUsage":@1}],
             @"VendorID":@0, @"ProductID":@0, @"VersionNumber":@0, @"ReportInterval":@8000}[key];
}
- (BOOL)setProperty:(id)value forKey:(NSString *)key forService:(id)sender { return YES; }
- (id)copyEventMatching:(id)match forService:(id)sender { return nil; }
- (BOOL)setOutputEvent:(id)event forService:(id)sender { return YES; }
- (void)notification:(unsigned)type withProperty:(id)info forService:(id)sender {}
@end

@interface PointerDevice : SideButton
@property(nonatomic) BOOL keyboard;
@end
@implementation PointerDevice
- (id)propertyForKey:(NSString *)key forService:(id)sender {
    NSNumber *usage = self.keyboard ? @6 : @2;
    NSDictionary *pair = @{@"DeviceUsagePage":@1, @"DeviceUsage":usage};
    return @{@"PrimaryUsagePage":@1, @"PrimaryUsage":usage, @"Built-In":@NO,
             @"Transport":@"USB", @"Product":self.keyboard ? @"rootplex keyboard" : @"rootplex mouse",
             @"DeviceUsagePairs":self.keyboard ? @[pair] : @[pair,@{@"DeviceUsagePage":@1,@"DeviceUsage":@1}],
             @"HIDPointerResolution":@(400<<16), @"HIDPointerAccelerationType":@"HIDMouseAcceleration"}[key]
        ?: [super propertyForKey:key forService:sender];
}
@end

static id<VirtualInput> startDevice(PointerDevice *delegate) {
    id<VirtualInput> device = [NSClassFromString(@"HIDVirtualEventService") new];
    [device setDelegate:delegate];
    [device setDispatchQueue:dispatch_queue_create("rootplex.simulator.pointer",NULL)];
    [device activate];
    return device;
}

// Darwin notifications are scoped to the simulated device.
static const char *hidePointer = "dev.rootplex.simulator.hide-pointer";
#include "input.h"

static BOOL lockButton(void) {
    if (!dlopen("/System/Library/PrivateFrameworks/HID.framework/HID", RTLD_NOW)) return NO;
    void *io = dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", RTLD_NOW);
    if (!io) return NO;
    CFTypeRef (*keyboard)(void *,uint64_t,unsigned,unsigned,Boolean,unsigned) =
        dlsym(io,"IOHIDEventCreateKeyboardEvent");
    id<VirtualInput> input = [NSClassFromString(@"HIDVirtualEventService") new];
    if (!keyboard || !input) return NO;
    __attribute__((objc_precise_lifetime)) SideButton *delegate = [SideButton new];
    [input setDelegate:delegate];
    [input setDispatchQueue:dispatch_queue_create("rootplex.simulator.button",NULL)];
    [input activate];
    usleep(300000);
    BOOL ok = YES;
    for (int down=1; down>=0; --down) {
        id event = CFBridgingRelease(keyboard(NULL,mach_absolute_time(),12,48,down,0));
        if (!event || ![input dispatchEvent:event]) ok = NO;
        usleep(60000);
    }
    [input cancel];
    return ok;
}

int main(int argc, char **argv) {
    @autoreleasepool {
        if (argc != 2) return 2;
        NSString *arg = @(argv[1]);
        if ([arg isEqual:@"hide"]) return notify_post(hidePointer) != NOTIFY_STATUS_OK;
        if ([arg isEqual:@"input"]) return streamInput();
        if ([arg isEqual:@"lock"]) return !lockButton();
        Class cls = NSClassFromString(@"CMAngleManager");
        if (![cls respondsToSelector:@selector(isAvailable)] || ![cls isAvailable]) {
            fprintf(stderr, "No hinge sensor on this runtime\n");
            return 1;
        }
        BOOL readOnly = [arg isEqual:@"get"];
        double target = arg.doubleValue;
        id<AngleSensor> sensor = [cls new];
        __block BOOL done = NO;
        [sensor startAngleUpdatesToQueue:NSOperationQueue.mainQueue handler:^(id sample) {
            NSString *key = [sample respondsToSelector:NSSelectorFromString(@"mechanicalAngleDegrees")] ?
                @"mechanicalAngleDegrees" : @"angleDegrees";
            double angle = [[sample valueForKey:key] doubleValue];
            if (!done && (readOnly || fabs(angle-target) < 0.51)) {
                printf("%.2f\n", angle);
                fflush(stdout);
                done = YES;
            }
        }];
        if (!readOnly && !sendControl(@"hinge-slider-control", @"range", @(target))) {
            fprintf(stderr, "Hinge event unavailable\n");
            return 1;
        }
        NSDate *deadline = [NSDate dateWithTimeIntervalSinceNow:3];
        while (!done && (deadline.timeIntervalSinceNow > 0))
            [NSRunLoop.mainRunLoop runUntilDate:[NSDate dateWithTimeIntervalSinceNow:0.025]];
        [sensor stopAngleUpdates];
        if (!done) fprintf(stderr, "Hinge sensor did not confirm %s\n", argv[1]);
        return !done;
    }
}
