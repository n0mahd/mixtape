//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <QuartzCore/CAMetalLayer.h>

static void mixtape_cap_metal_layer(CALayer *layer) {
    if (layer == nil) {
        return;
    }
    if (@available(macOS 10.13.2, *)) {
        if ([layer isKindOfClass:[CAMetalLayer class]]) {
            CAMetalLayer *metalLayer = (CAMetalLayer *)layer;
            if (metalLayer.maximumDrawableCount > 2) {
                metalLayer.maximumDrawableCount = 2;
            }
        }
    }
}

void mixtape_trim_metal_drawables(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (NSApp == nil) {
            return;
        }
        NSArray<NSWindow *> *windows = [NSApp windows];
        for (NSWindow *win in windows) {
            if (win == nil) {
                continue;
            }
            BOOL isTarget = [win.title isEqualToString:@"Mixtape"] || ![win isKindOfClass:[NSPanel class]];
            if (!isTarget) {
                continue;
            }
            CALayer *rootLayer = win.contentView.layer;
            if (rootLayer == nil) {
                continue;
            }
            mixtape_cap_metal_layer(rootLayer);
            for (CALayer *sub in rootLayer.sublayers) {
                mixtape_cap_metal_layer(sub);
            }
        }
    });
}
