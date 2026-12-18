#import "native_darwin.h"
#import <Foundation/Foundation.h>
#import <dlfcn.h>
extern id simulatorDevice;
@protocol RootplexAXAPI
- (id)accessibilityPlatformTranslationToken;
- (void)sendAccessibilityRequestAsync:(id)req
                      completionQueue:(dispatch_queue_t)q
                    completionHandler:(void (^)(id))cb;
+ (id)sharedInstance;
- (void)setBridgeTokenDelegate:(id)d;
- (void)setSupportsDelegateTokens:(BOOL)y;
- (id)frontmostApplicationWithDisplayId:(unsigned)i bridgeDelegateToken:(id)t;
- (id)macPlatformElementFromTranslation:(id)t;
- (id)accessibilityAttributeValue:(id)name;
- (CGRect)accessibilityFrame;
- (id)accessibilityLabel;
- (id)accessibilityRole;
@end
@interface RootplexAXBridge : NSObject
@end
@implementation RootplexAXBridge
- (CGRect)accessibilityTranslationConvertPlatformFrameToSystem:(CGRect)f withToken:(id)t {
    return f;
}
- (id)accessibilityTranslationRootParentWithToken:(id)t {
    return nil;
}
- (id)accessibilityTranslationDelegateBridgeCallbackWithToken:(id)t {
    return ^id(id req) {
      // The completion can arrive after timeout. A copied block keeps
      // its condition and response container alive in that case.
      NSCondition *done = [[[NSCondition alloc] init] autorelease];
      NSMutableArray *responses = [NSMutableArray array];
      [simulatorDevice sendAccessibilityRequestAsync:req
                                     completionQueue:dispatch_get_global_queue(0, 0)
                                   completionHandler:^(id r) {
                                     [done lock];
                                     [responses addObject:r ?: NSNull.null];
                                     [done signal];
                                     [done unlock];
                                   }];
      NSDate *limit = [NSDate dateWithTimeIntervalSinceNow:2];
      [done lock];
      while (!responses.count && [done waitUntilDate:limit]) {}
      id result = responses.firstObject;
      [done unlock];
      return result == NSNull.null ? nil : result;
    };
}
@end

// Keep frames in guest points until the final conversion to screenshot pixels.
static NSDictionary *node(id element, double sx, double sy, NSUInteger depth, NSUInteger *remaining) {
    if (!*remaining || depth > 64)
        return nil;
    --*remaining;
    CGRect f = [element accessibilityFrame];
    NSMutableArray *children = [NSMutableArray array];
    for (id child in [element accessibilityAttributeValue:@"AXChildren"]) {
        NSDictionary *item = node(child, sx, sy, depth + 1, remaining);
        if (!item)
            return nil;
        [children addObject:item];
    }
    id label = [element accessibilityLabel] ?: [element accessibilityAttributeValue:@"AXTitle"];
    return @{
        @"id" : [[element accessibilityAttributeValue:@"AXIdentifier"] description] ?: @"",
        @"focused" : @([[element accessibilityAttributeValue:@"AXFocused"] boolValue]),
        @"role" : [[element accessibilityRole] description] ?: @"",
        @"label" : [label description] ?: @"",
        @"x" : @(round(f.origin.x * sx)),
        @"y" : @(round(f.origin.y * sy)),
        @"width" : @(round(f.size.width * sx)),
        @"height" : @(round(f.size.height * sy)),
        @"children" : children
    };
}

char *accessibilityTree(unsigned display, double width, double height) {
    @autoreleasepool {
        @try {
            static RootplexAXBridge *bridge;
            if (!bridge) {
                if (!dlopen("/System/Library/PrivateFrameworks/AccessibilityPlatformTranslation.framework/"
                            "AccessibilityPlatformTranslation",
                            RTLD_NOW))
                    return NULL;
                bridge = [RootplexAXBridge new];
            }
            id translator = [NSClassFromString(@"AXPTranslator") sharedInstance];
            [translator setSupportsDelegateTokens:YES];
            [translator setBridgeTokenDelegate:bridge];
            id token = [simulatorDevice accessibilityPlatformTranslationToken];
            id app = [translator frontmostApplicationWithDisplayId:display bridgeDelegateToken:token];
            id root = [translator macPlatformElementFromTranslation:app];
            if (!root)
                return NULL;
            CGRect frame = [root accessibilityFrame];
            if (frame.size.width <= 0 || frame.size.height <= 0)
                return NULL;
            NSUInteger remaining = 5000;
            NSDictionary *tree =
                node(root, width / frame.size.width, height / frame.size.height, 0, &remaining);
            if (!tree)
                return NULL;
            NSData *data = [NSJSONSerialization dataWithJSONObject:tree options:0 error:NULL];
            if (!data)
                return NULL;
            return strndup(data.bytes, data.length);
        } @catch (NSException *ex) {
            return NULL;
        }
    }
}
