// Opt-in simulator smoke test. Expose received UIKit events through accessibility.
#import <UIKit/UIKit.h>

@interface Probe : UIResponder <UIApplicationDelegate, UIWindowSceneDelegate>
@property(nonatomic,strong) UIWindow *window;
@property(nonatomic,strong) UILabel *status;
@end

@implementation Probe { CGPoint start; }
- (void)changed:(UITextField *)field {
    self.status.text = [@"typed:" stringByAppendingString:field.text];
}
- (void)received:(UIGestureRecognizer *)gesture {
    CGPoint end = [gesture locationInView:gesture.view];
    if (gesture.state == UIGestureRecognizerStateBegan) start = end;
    if (gesture.state == UIGestureRecognizerStateEnded)
        self.status.text = [gesture.name isEqual:@"hold"] && fabs(end.x-start.x)>50 ? @"drag" : gesture.name;
}
- (void)scene:(UIScene *)scene willConnectToSession:(UISceneSession *)session options:(UISceneConnectionOptions *)options {
    self.window = [[UIWindow alloc] initWithWindowScene:(UIWindowScene *)scene];
    self.window.rootViewController = [UIViewController new];
    UIView *view = self.window.rootViewController.view;
    view.backgroundColor = UIColor.systemBackgroundColor;
    self.status = [[UILabel alloc] initWithFrame:CGRectMake(10,80,300,50)];
    NSProcessInfo *process = NSProcessInfo.processInfo;
    self.status.text = [process.arguments containsObject:@"-UITesting"] && [process.environment[@"PROBE"] isEqual:@"1"] ? @"ready" : @"launch failed";
    self.status.accessibilityIdentifier = @"status";
    [view addSubview:self.status];
    UITextField *field = [[UITextField alloc] initWithFrame:CGRectMake(10,140,290,50)];
    field.accessibilityIdentifier = @"field";
    field.borderStyle = UITextBorderStyleRoundedRect;
    field.autocorrectionType = UITextAutocorrectionTypeNo;
    field.autocapitalizationType = UITextAutocapitalizationTypeNone;
    [field addTarget:self action:@selector(changed:) forControlEvents:UIControlEventEditingChanged];
    [view addSubview:field];
    UIView *pad = [[UIView alloc] initWithFrame:CGRectMake(0,200,view.bounds.size.width,400)];
    pad.backgroundColor = UIColor.lightGrayColor;
    [view addSubview:pad];
    UITapGestureRecognizer *twice = [UITapGestureRecognizer new];
    twice.numberOfTapsRequired = 2;
    NSDictionary *gestures = @{@"double":twice,@"hold":[UILongPressGestureRecognizer new],
                                @"pinch":[UIPinchGestureRecognizer new],@"twist":[UIRotationGestureRecognizer new],
                                @"pan":[UIPanGestureRecognizer new]};
    for (NSString *name in gestures) {
        UIGestureRecognizer *g = gestures[name];
        g.name = name;
        [g addTarget:self action:@selector(received:)];
        [pad addGestureRecognizer:g];
    }
    [self.window makeKeyAndVisible];
}
@end

int main(int argc,char **argv) {
    @autoreleasepool { return UIApplicationMain(argc,argv,nil,NSStringFromClass(Probe.class)); }
}
