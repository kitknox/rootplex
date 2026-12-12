#import <AVFoundation/AVFoundation.h>
#import <CoreGraphics/CoreGraphics.h>
#include <dlfcn.h>
#include <libproc.h>
#include <unistd.h>

// Query existing decisions only. The platform offers no public full disk
// access query. An unavailable preflight symbol is an unknown decision,
// never a reason to probe a protected document or request consent.
int rootplex_disk_status(void) {
    void *tcc = dlopen("/System/Library/PrivateFrameworks/TCC.framework/TCC", RTLD_LAZY | RTLD_LOCAL);
    if (!tcc) return -1;
    int (*preflight)(CFStringRef, CFDictionaryRef) = dlsym(tcc, "TCCAccessPreflight");
    const CFStringRef *service = dlsym(tcc, "kTCCServiceSystemPolicyAllFiles");
    int result = preflight && service && *service ? preflight(*service, NULL) : -1;
    dlclose(tcc);
    return result;
}

int rootplex_screen_status(void) {
    if (@available(macOS 10.15, *)) return CGPreflightScreenCaptureAccess() ? 0 : 1;
    return -1;
}

int rootplex_capture_status(int camera) {
    @autoreleasepool {
        if (@available(macOS 10.14, *)) {
            AVMediaType media = camera ? AVMediaTypeVideo : AVMediaTypeAudio;
            switch ([AVCaptureDevice authorizationStatusForMediaType:media]) {
            case AVAuthorizationStatusAuthorized: return 0;
            case AVAuthorizationStatusRestricted:
            case AVAuthorizationStatusDenied: return 1;
            case AVAuthorizationStatusNotDetermined: return 2;
            default: break;
            }
        }
        return -1;
    }
}

int rootplex_responsible_path(char *path, int capacity) {
    pid_t (*responsible)(pid_t) = dlsym(RTLD_DEFAULT, "responsibility_get_pid_responsible_for_pid");
    if (!responsible) return 0;
    pid_t pid = responsible(getpid());
    return pid > 0 && proc_pidpath(pid, path, capacity) > 0;
}

// An authorized client can forward an extension already issued by macOS.
// Keep a usable grant for this process's lifetime. Release it immediately
// if it did not allow the server to open the file that was requested.
int64_t rootplex_consume(const char *token) {
    int64_t (*consume)(const char *) = dlsym(RTLD_DEFAULT, "sandbox_extension_consume");
    if (!consume || !dlsym(RTLD_DEFAULT, "sandbox_extension_release")) return -1;
    return consume(token);
}

void rootplex_release(int64_t grant) {
    int (*release)(int64_t) = dlsym(RTLD_DEFAULT, "sandbox_extension_release");
    if (release) release(grant);
}
