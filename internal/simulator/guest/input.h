// On Duo the legacy digitizer can be disconnected when CoreDevice owns
// a display. Match the guest touchscreen by its per-boot display UUID.
typedef struct {
    id (*connect)(void *,int,void *);
    CFArrayRef (*services)(id);
    CFTypeRef (*property)(id,id);
    NSNumber *(*identifier)(id);
    void (*dispatch)(id,id);
    CFTypeRef (*hand)(void *,uint64_t,int,int,int,int,int,double,double,double,double,double,Boolean,Boolean,unsigned);
    CFTypeRef (*finger)(void *,uint64_t,int,int,int,double,double,double,double,double,Boolean,Boolean,unsigned);
    CFTypeRef (*key)(void *,uint64_t,unsigned,unsigned,Boolean,unsigned);
    void (*append)(id,id,int);
    void (*sender)(id,uint64_t);
    void (*field)(id,int,int);
} InputAPI;

static uint64_t touchscreen(InputAPI api, id client, NSString *uuid) {
    NSArray *services = CFBridgingRelease(api.services(client));
    for (id service in services) {
        NSString *product = CFBridgingRelease(api.property(service,@"Product"));
        if ([product containsString:uuid]) return api.identifier(service).unsignedLongLongValue;
    }
    return 0;
}

static int streamInput(void) {
    void *io = dlopen("/System/Library/Frameworks/IOKit.framework/IOKit", RTLD_NOW);
    if (!io) return 1;
    InputAPI api;
#define LOAD(field, name) if (!(api.field = dlsym(io,"IOHID" #name))) return 1
    LOAD(connect,EventSystemClientCreateWithType);
    LOAD(services,EventSystemClientCopyServices);
    LOAD(property,ServiceClientCopyProperty);
    LOAD(identifier,ServiceClientGetRegistryID);
    LOAD(dispatch,EventSystemClientDispatchEvent);
    LOAD(hand,EventCreateDigitizerEvent);
    LOAD(finger,EventCreateDigitizerFingerEvent);
    LOAD(key,EventCreateKeyboardEvent);
    LOAD(append,EventAppendEvent);
    LOAD(sender,EventSetSenderID);
    LOAD(field,EventSetIntegerValue);
#undef LOAD
    id client = api.connect(NULL,4,NULL);
    if (!client) return 1;
    char line[256], uuid[64];
    uint64_t sender = 0;
    BOOL dragging = NO;
    while (fgets(line,sizeof line,stdin)) {
        @autoreleasepool {
            double x,y;
            unsigned down,code;
            id event = nil;
            if (sscanf(line,"touch %63s %lf %lf %u",uuid,&x,&y,&down)==4) {
                if (!dragging) sender = touchscreen(api,client,@(uuid));
                if (sender) {
                    uint64_t now = mach_absolute_time();
                    unsigned mask = dragging && down ? 4 : 7; // position, range and touch
                    event = CFBridgingRelease(api.hand(NULL,now,3,0,0,mask,0,x,y,0,0,0,down,down,0));
                    id child = CFBridgingRelease(api.finger(NULL,now,1,1,mask,x,y,0,0,0,down,down,0));
                    if (event && child) {
                        api.field(event,0xb0019,1); // display integrated
                        api.field(child,0xb0014,5);
                        api.field(child,0xb0015,5);
                        api.append(event,child,0);
                        api.sender(event,sender);
                        dragging = down;
                    } else event = nil;
                }
            } else if (sscanf(line,"key %u %u",&code,&down)==2) {
                event = CFBridgingRelease(api.key(NULL,mach_absolute_time(),7,code,down,0));
            }
            if (event) api.dispatch(client,event);
            puts(event ? "ok" : "unavailable");
            fflush(stdout);
        }
    }
    return 0;
}
