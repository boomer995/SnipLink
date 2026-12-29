const std = @import("std");
const types = @import("platform/platform.zig");
const config = @import("core/config.zig");
const Session = @import("capture/session.zig").OverlaySession;
const Tool = @import("editor/tools.zig").ToolKind;
const expect = std.testing.expect;
const equal = std.testing.expectEqual;
const alt = types.MOD_ALT;

test "a tall pin can always zoom back to its initial fit" {
    const zoom = @import("capture/pin.zig").zoom;
    const fit: f32 = 936.0 / 24000.0;
    try equal(fit, zoom(fit, -1, 24000, fit));
    const larger = zoom(fit, 1, 24000, fit);
    try expect(larger > fit and larger < 0.05);
    try equal(@as(f32, 936), @round(24000 * zoom(larger, -1, 24000, fit)));
    try equal(fit, zoom(0.1, -40, 24000, fit));
    try equal(fit, zoom(-1, 0, 24000, fit));
    try equal(@as(f32, 0.05), zoom(0.05, -1, 800, 1));
    try equal(@as(f32, 0.99), zoom(0.99, 0, 800, 1));
    try equal(@as(f32, 1), zoom(0.95, 1, 800, 1));
    try equal(@as(f32, 0.5), zoom(1, 0, 32000, fit));
}

fn measure(_: ?*anyopaque, _: *const types.Font, _: [*]const u8, len: usize) callconv(.c) types.Size {
    return .{ .width = @intCast(len * 12), .height = 32 };
}

fn editor(cfg: *config.Config, tool: Tool) Session {
    var s = Session.init(std.testing.allocator, &.{ .text_measure = measure }, cfg);
    s.displays.count = 1;
    s.displays.displays[0] = .{ .pixel_width = 1200, .pixel_height = 900 };
    s.phase = .editing;
    s.selection = .{ .left = 20, .top = 20, .right = 1100, .bottom = 800 };
    s.active_tool = tool;
    return s;
}

fn pointer(s: *Session, kind: types.PointerKind, x: i32, y: i32, mods: u32) void {
    s.on_pointer(&.{ .kind = kind, .button = if (kind == .move) .none else .left, .x = x, .y = y, .modifiers = mods });
}

fn drag(s: *Session, x: i32, y: i32, dx: i32, dy: i32, mods: u32) void {
    pointer(s, .down, x, y, mods);
    pointer(s, .move, x + dx, y + dy, mods);
    pointer(s, .up, x + dx, y + dy, mods);
}

// Overwrite the same padded display buffer on every capture. A pixel identifies
// both the frame and its original coordinates, including outside the first crop.
const ScreenHost = struct {
    const stride = 132;
    const older = types.KeyEvent{ .virtual_key = 188, .is_down = true };
    const newer = types.KeyEvent{ .virtual_key = 190, .is_down = true };
    const enter = types.KeyEvent{ .virtual_key = 13, .key = .enter, .is_down = true };
    const first = types.Rect{ .left = 4, .top = 8, .right = 46, .bottom = 33 };
    const second = types.Rect{ .left = 55, .top = 49, .right = 116, .bottom = 91 };

    cfg: config.Config = .{},
    backend: types.Platform = .{},
    pixels: [stride * 96]u32 = undefined,
    width: i32 = 128,
    frame: u32 = 0xff000000,
    shown: u32 = 0,
    fail_switch: bool = false,
    fail_copy: bool = false,
    copied: types.Size = .{},
    top_left: u32 = 0,
    bottom_right: u32 = 0,
    center: u32 = 0,

    fn session(self: *ScreenHost) Session {
        self.backend = .{ .context = self, .capture_begin = begin, .capture_background = background, .clipboard_write_image = copy, .text_measure = measure };
        return Session.init(std.testing.allocator, &self.backend, &self.cfg);
    }

    fn begin(ctx: ?*anyopaque, out: *types.DisplayList) callconv(.c) bool {
        const self: *ScreenHost = @ptrCast(@alignCast(ctx.?));
        self.frame += 0x10000;
        self.shown = self.frame;
        for (&self.pixels, 0..) |*p, i| p.* = self.frame + @as(u32, @intCast(i));
        out.count = 1;
        out.displays[0] = .{
            .bounds = .{ .right = self.width, .bottom = 96 },
            .pixel_width = self.width,
            .pixel_height = 96,
            .stride_pixels = stride,
            .pixels_bgra = &self.pixels,
        };
        return true;
    }

    fn background(ctx: ?*anyopaque, display: i32, pixels: ?[*]const u32, w: i32, h: i32) callconv(.c) bool {
        const self: *ScreenHost = @ptrCast(@alignCast(ctx.?));
        if (self.fail_switch or display != 0 or w != self.width or h != 96) return false;
        self.shown = if (pixels) |p| p[0] else self.frame;
        return true;
    }

    fn copy(ctx: ?*anyopaque, pixels: [*]const u32, w: i32, h: i32, pitch: i32) callconv(.c) bool {
        const self: *ScreenHost = @ptrCast(@alignCast(ctx.?));
        if (self.fail_copy) return false;
        self.copied = .{ .width = w, .height = h };
        self.top_left = pixels[0];
        self.bottom_right = pixels[@intCast((h - 1) * pitch + w - 1)];
        self.center = pixels[@intCast(@divTrunc(h, 2) * pitch + @divTrunc(w, 2))];
        return true;
    }

    fn check(self: *ScreenHost, s: *Session, key: types.KeyEvent, frame: u32, r: types.Rect) !void {
        self.copied = .{};
        s.on_key(&key);
        try expect(!s.is_active());
        try equal(r.width(), self.copied.width);
        try equal(r.height(), self.copied.height);
        try equal(frame + @as(u32, @intCast(r.top * stride + r.left)), self.top_left);
        try equal(frame + @as(u32, @intCast((r.bottom - 1) * stride + r.right - 1)), self.bottom_right);
    }

    fn select(s: *Session, r: types.Rect) void {
        drag(s, r.left, r.top, r.width() - 1, r.height() - 1, 0);
    }

    fn capture(self: *ScreenHost, s: *Session, r: types.Rect) !u32 {
        try expect(s.begin(.edit));
        select(s, r);
        try self.check(s, enter, self.frame, r);
        return self.frame;
    }
};

test "screen history restores the region, supports direct copy and can crop beyond the old selection" {
    var host = ScreenHost{};
    var s = host.session();
    defer s.deinit();
    const a = try host.capture(&s, ScreenHost.first);
    const b = try host.capture(&s, ScreenHost.second);
    try expect(s.begin(.edit));
    s.on_key(&ScreenHost.older);
    try equal(b, host.shown);
    try equal(ScreenHost.second, s.selection);
    s.on_key(&ScreenHost.older);
    try equal(a, host.shown);
    pointer(&s, .move, 121, 93, 0);
    s.on_snap_result(0, &.{ScreenHost.second}, 1);
    try expect(s.phase == .choosing);
    try equal(ScreenHost.first, s.selection);
    s.on_key(&ScreenHost.newer);
    try equal(b, host.shown);
    s.on_key(&ScreenHost.newer);
    try equal(host.frame, host.shown);
    ScreenHost.select(&s, ScreenHost.first);
    try host.check(&s, ScreenHost.enter, host.frame, ScreenHost.first);

    try expect(s.begin(.edit));
    s.on_key(&ScreenHost.older);
    s.on_key(&ScreenHost.older);
    const mods = if (@import("builtin").os.tag == .macos) types.MOD_SUPER else types.MOD_CTRL;
    try host.check(&s, .{ .key = .c, .virtual_key = 'C', .is_down = true, .modifiers = mods }, b, ScreenHost.second);
    try expect(s.begin(.edit));
    // Copying from history must not prepend a duplicate and shift the index.
    s.on_key(&ScreenHost.older);
    s.on_key(&ScreenHost.older);
    try equal(b, host.shown);
    ScreenHost.select(&s, ScreenHost.first);
    try host.check(&s, ScreenHost.enter, b, ScreenHost.first);
}

test "returning from a previous screen preserves the current selection, annotations and undo" {
    var host = ScreenHost{};
    var s = host.session();
    defer s.deinit();
    const prior = try host.capture(&s, ScreenHost.first);
    try expect(s.begin(.edit));
    ScreenHost.select(&s, ScreenHost.second);
    s.trigger_toolbar_button(.tool_arrow);
    drag(&s, 65, 70, 40, 0, 0);
    s.on_key(&ScreenHost.older);
    try equal(prior, host.shown);
    try equal(@as(usize, 0), s.annotations.items.items.len);
    s.on_key(&ScreenHost.newer);
    try equal(host.frame, host.shown);
    try equal(ScreenHost.second, s.selection);
    try expect(s.phase == .editing and s.annotations.can_undo());
    try equal(Tool.arrow, s.annotations.items.items[0].tool);
    s.on_key(&ScreenHost.older);
    _ = s.recall(.clear);
    try expect(!s.is_active());
    try expect(s.begin(.edit));
    s.on_key(&ScreenHost.older);
    try equal(host.frame, host.shown);
    s.cancel();
}

test "a save dialog that opens another session cannot cache the unfinished screen" {
    var host = ScreenHost{};
    var s = host.session();
    defer s.deinit();
    const dialog = struct {
        var current: *Session = undefined;
        fn save(_: ?*anyopaque, _: [*:0]const u8, _: [*]const u32, _: i32, _: i32, _: i32) callconv(.c) bool {
            current.cancel();
            if (!current.begin(.edit)) return false;
            ScreenHost.select(current, ScreenHost.second);
            return true;
        }
    };
    dialog.current = &s;
    host.backend.image_save_dialog = dialog.save;
    try expect(s.begin(.edit));
    ScreenHost.select(&s, ScreenHost.first);
    s.finish_save();
    try expect(s.is_active());
    try equal(ScreenHost.second, s.selection);
    s.on_key(&ScreenHost.older);
    try equal(host.frame, host.shown);
    try expect(s.phase == .editing);
    s.cancel();
}

test "direct copy preserves old marks, dragging over the same pixels starts clean" {
    var host = ScreenHost{};
    var s = host.session();
    defer s.deinit();
    try expect(s.begin(.edit));
    const frame = host.frame;
    ScreenHost.select(&s, ScreenHost.second);
    s.trigger_toolbar_button(.tool_line);
    drag(&s, 65, 70, 40, 0, 0);
    try host.check(&s, ScreenHost.enter, frame, ScreenHost.second);
    const marked = host.center;
    const original = host.pixels[70 * ScreenHost.stride + 85];
    try expect(marked != original);

    try expect(s.begin(.edit));
    s.on_key(&ScreenHost.older);
    try host.check(&s, ScreenHost.enter, frame, ScreenHost.second);
    try equal(marked, host.center);
    try expect(s.begin(.edit));
    s.on_key(&ScreenHost.older);
    ScreenHost.select(&s, ScreenHost.second);
    try host.check(&s, ScreenHost.enter, frame, ScreenHost.second);
    try equal(original, host.center);
}

test "cancelled and failed captures never become history, and a failed switch leaves the frame intact" {
    var host = ScreenHost{};
    var s = host.session();
    defer s.deinit();
    const a = try host.capture(&s, ScreenHost.first);
    try expect(s.begin(.edit));
    ScreenHost.select(&s, ScreenHost.second);
    host.fail_copy = true;
    s.on_key(&ScreenHost.enter);
    try expect(s.is_active());
    s.cancel();
    host.fail_copy = false;
    host.width = 124;
    try expect(s.begin(.edit));
    s.on_key(&ScreenHost.older);
    try equal(host.frame, host.shown);
    s.cancel();
    host.width = 128;
    try expect(s.begin(.edit));
    host.fail_switch = true;
    s.on_key(&ScreenHost.older);
    try expect(s.selection.is_empty());
    host.fail_switch = false;
    s.on_key(&ScreenHost.older);
    try equal(a, host.shown);
    host.fail_switch = true;
    s.on_key(&ScreenHost.newer);
    try host.check(&s, ScreenHost.enter, a, ScreenHost.first);
}

test "screen history respects editing, modifiers, clearing and disabling history" {
    var host = ScreenHost{};
    var s = host.session();
    defer s.deinit();
    _ = try host.capture(&s, ScreenHost.first);
    try expect(s.begin_pin_edit(ScreenHost.second));
    s.on_key(&ScreenHost.older);
    try equal(host.frame, host.shown);
    s.cancel();
    try expect(s.begin(.edit));
    s.on_key(&.{ .virtual_key = 188, .modifiers = types.MOD_SHIFT, .is_down = true });
    try equal(host.frame, host.shown);
    ScreenHost.select(&s, ScreenHost.second);
    s.trigger_toolbar_button(.tool_text);
    drag(&s, 75, 69, 0, 0, 0);
    s.on_text_input("hello");
    s.on_key(&ScreenHost.older);
    try expect(s.text_caret(0) != null);
    try equal(host.frame, host.shown);
    s.cancel();
    _ = s.recall(.clear);
    try expect(s.begin(.edit));
    s.on_key(&ScreenHost.older);
    try equal(host.frame, host.shown);
    s.cancel();
    _ = try host.capture(&s, ScreenHost.first);
    host.cfg.keep_history = false;
    _ = s.recall(.settings);
    _ = try host.capture(&s, ScreenHost.second);
    host.cfg.keep_history = true;
    _ = s.recall(.settings);
    try expect(s.begin(.edit));
    s.on_key(&ScreenHost.older);
    try equal(host.frame, host.shown);
    s.cancel();
}

test "drag an older line with another tool, undo once, then draw across the same line" {
    var cfg = config.Config{};
    var s = editor(&cfg, .line);
    defer s.deinit();
    drag(&s, 100, 200, 250, 0, 0);
    drag(&s, 100, 310, 250, 0, 0);
    s.active_tool = .pen;
    try equal(types.Cursor.move, s.cursor_at(0, .{ .x = 200, .y = 200 }));
    drag(&s, 200, 200, 10, 30, 0);
    try equal(2, s.annotations.items.items.len);
    try equal(230, s.annotations.items.items[0].start.y);
    try equal(310, s.annotations.items.items[1].start.y);
    s.trigger_toolbar_button(.action_undo);
    try equal(200, s.annotations.items.items[0].start.y);
    s.trigger_toolbar_button(.action_redo);
    try equal(230, s.annotations.items.items[0].start.y);
    pointer(&s, .move, 200, 230, alt);
    try equal(types.Cursor.cross, s.cursor_at(0, .{ .x = 200, .y = 230 }));
    drag(&s, 200, 230, 0, 140, alt);
    try equal(3, s.annotations.items.items.len);
    try equal(Tool.pen, s.annotations.items.items[2].tool);
    try equal(230, s.annotations.items.items[0].start.y);
}

test "Alt bypasses selected endpoints and shape handles, gestures stay fixed after press" {
    var cfg = config.Config{};
    var s = editor(&cfg, .line);
    defer s.deinit();
    drag(&s, 100, 150, 200, 0, 0);
    drag(&s, 300, 150, 30, 0, 0);
    try equal(330, s.annotations.items.items[0].end.x);
    pointer(&s, .down, 330, 150, alt);
    pointer(&s, .move, 430, 230, 0);
    pointer(&s, .up, 430, 230, 0);
    try equal(2, s.annotations.items.items.len);
    try equal(330, s.annotations.items.items[0].end.x);
    try equal(330, s.annotations.items.items[1].start.x);
    try equal(430, s.annotations.items.items[1].end.x);
    s.active_tool = .rect;
    drag(&s, 500, 300, 180, 160, 0);
    drag(&s, 500, 300, 90, 90, alt);
    try equal(4, s.annotations.items.items.len);
    try equal(500, s.annotations.items.items[2].start.x);
    try equal(500, s.annotations.items.items[3].start.x);
    // The middle handle resizes, the adjacent stroke moves the rectangle.
    pointer(&s, .down, 545, 300, 0);
    try expect(s.resize_anno == .top);
    pointer(&s, .up, 545, 300, 0);
    pointer(&s, .down, 525, 300, 0);
    try expect(s.resize_anno == .none);
    pointer(&s, .move, 555, 310, alt);
    pointer(&s, .up, 555, 310, alt);
    try equal(4, s.annotations.items.items.len);
    try equal(530, s.annotations.items.items[3].start.x);
}

test "text frame moves on all sides at different display scales, corners resize" {
    for ([_]f32{ 1, 1.5, 2 }) |scale| {
        var cfg = config.Config{};
        var s = editor(&cfg, .text);
        defer s.deinit();
        s.displays.displays[0].scale_factor = scale;
        drag(&s, 270, 260, 0, 0, 0);
        s.on_text_input("hello world");
        const a = &s.annotations.items.items[0];
        for (0..4) |side| {
            const box = a.handle_box(scale).?;
            const x = switch (side) {
                0 => box.left,
                1 => box.right,
                else => @divTrunc(box.left + box.right, 2),
            };
            const y = switch (side) {
                2 => box.top,
                3 => box.bottom,
                else => @divTrunc(box.top + box.bottom, 2),
            };
            const old = a.start;
            try equal(types.Cursor.move, s.cursor_at(0, .{ .x = x, .y = y }));
            drag(&s, x, y, 20, 10, 0);
            try equal(old.x + 20, a.start.x);
            try equal(old.y + 10, a.start.y);
            try expect(s.text_caret(0) != null);
        }
        const box = a.handle_box(scale).?;
        pointer(&s, .down, box.left, box.top, 0);
        try expect(s.resize_anno != .none);
        pointer(&s, .up, box.left, box.top, 0);
        // The outer half of a corner grip also belongs to the same text.
        drag(&s, box.left - @as(i32, @intFromFloat(4 * scale)), box.top, 0, 0, alt);
        try equal(1, s.annotations.items.items.len);
        try equal(0, s.text_cursor.offset);
    }
}

test "Alt selects text instead of moving it, switches caret and creates text only on empty space" {
    var cfg = config.Config{};
    var s = editor(&cfg, .text);
    defer s.deinit();
    drag(&s, 200, 200, 0, 0, 0);
    s.on_text_input("abcdefgh");
    const before = s.annotations.items.items[0].start;
    drag(&s, 224, before.y + 16, 24, 0, 0);
    try equal(2, s.text_cursor.anchor);
    try equal(4, s.text_cursor.offset);
    drag(&s, 500, 300, 0, 0, alt);
    s.on_text_input("second");
    const box = s.annotations.items.items[0].handle_box(1).?;
    drag(&s, box.left, box.top, 36, 16, alt);
    try equal(2, s.annotations.items.items.len);
    try equal(0, s.picked_anno.?);
    try equal(before, s.annotations.items.items[0].start);
    try expect(s.text_cursor.offset > s.text_cursor.anchor);
    drag(&s, 236, before.y + 16, 0, 0, alt);
    try equal(3, s.text_cursor.offset);
    s.on_text_input("X");
    try std.testing.expectEqualStrings("abcXdefgh", s.annotations.items.items[0].text_utf8.items);
}

test "all drawing tools grab an existing object by default and bypass it with Alt" {
    for ([_]Tool{ .rect, .ellipse, .star, .line, .arrow, .pen, .marker, .spot, .mosaic, .lens, .number }) |tool| {
        var cfg = config.Config{};
        var s = editor(&cfg, .line);
        defer s.deinit();
        drag(&s, 160, 220, 300, 0, 0);
        s.picked_anno = null;
        s.active_tool = tool;
        drag(&s, 300, 220, 40, 30, 0);
        try equal(1, s.annotations.items.items.len);
        try equal(250, s.annotations.items.items[0].start.y);
        drag(&s, 320, 250, 110, 100, alt);
        try equal(2, s.annotations.items.items.len);
        try equal(tool, s.annotations.items.items[1].tool);
        try equal(250, s.annotations.items.items[0].start.y);
    }
}

test "startup hint remains accessible next to the checkbox on both preference layouts" {
    var cfg = config.Config{};
    for ([_]bool{ false, true }) |permissions| {
        var ui = @import("ui/views/preferences.zig").PrefsUi{ .include_permissions_page = permissions };
        ui.layout(&cfg, &.{}, 714, 575, 1);
        var found = false;
        for (ui.widgets[0..ui.widget_count], 0..) |w, i| {
            if (w.id != .autostart) continue;
            const hint = ui.widgets[i + 1];
            try expect(hint.kind == .help and hint.hint.len > 0);
            try expect(hint.rect.left >= w.rect.right);
            const saved = cfg.autostart;
            var changed = false;
            _ = ui.on_mouse(&cfg, .down, hint.rect.left + 1, hint.rect.top + 1, 0, 0, &changed);
            try expect(!changed and saved == cfg.autostart);
            found = true;
        }
        try expect(found);
    }
}

fn clock(ctx: ?*anyopaque) callconv(.c) f64 {
    const ms: *const f64 = @ptrCast(@alignCast(ctx.?));
    return ms.*;
}

test "quick brush strokes restart the one second window even on a double click" {
    for ([_]Tool{ .pen, .marker }) |tool| {
        var ms: f64 = 100;
        const host = types.Platform{ .context = &ms, .now_ms = clock };
        var cfg = config.Config{ .auto_copy_on_double_click = true };
        var s = editor(&cfg, tool);
        s.platform = &host;
        defer s.deinit();
        drag(&s, 160, 220, 300, 0, 0);
        ms += 80;
        pointer(&s, .double_click, 160, 220, 0);
        pointer(&s, .move, 160, 300, 0);
        pointer(&s, .up, 160, 300, 0);
        try equal(2, s.annotations.items.items.len);
        ms += 999;
        const p = types.Point{ .x = 300, .y = 220 };
        try equal(if (tool == .pen) types.Cursor.cross else types.Cursor.marker, s.cursor_at(0, p));
        pointer(&s, .down, p.x, p.y, 0);
        ms += 1200;
        pointer(&s, .move, p.x, 400, 0);
        pointer(&s, .up, p.x, 400, 0);
        try equal(3, s.annotations.items.items.len);
        ms += 1000;
        try equal(types.Cursor.move, s.cursor_at(0, p));
        drag(&s, p.x, p.y, 40, 0, 0);
        try equal(3, s.annotations.items.items.len);
        try equal(340, s.annotations.items.items[2].start.x);
        drag(&s, 340, 220, 100, 100, alt);
        try equal(4, s.annotations.items.items.len);
        drag(&s, 200, 220, 0, 30, types.MOD_CTRL);
        try equal(4, s.annotations.items.items.len);
        try equal(250, s.annotations.items.items[0].start.y);
    }
}

const PreviewHost = struct {
    uploads: usize = 0,
    magnifier_uploads: usize = 0,
    toolbar: bool = false,
    properties: bool = false,
    dim_left: types.Rect = .{},

    fn get(_: ?*anyopaque, _: i32, kind: types.LayerKind) callconv(.c) types.LayerHandle {
        return @intCast(@backingInt(kind));
    }

    fn box(ctx: ?*anyopaque, layer: types.LayerHandle, r: types.Rect, _: u8, visible: bool) callconv(.c) void {
        const self: *PreviewHost = @ptrCast(@alignCast(ctx.?));
        if (layer == @backingInt(types.LayerKind.dim_left)) self.dim_left = if (visible) r else .{};
        if (layer == @backingInt(types.LayerKind.toolbar)) self.toolbar = visible;
        if (layer == @backingInt(types.LayerKind.propbar)) self.properties = visible;
    }

    fn upload(ctx: ?*anyopaque, layer: types.LayerHandle, _: types.Rect, _: [*]const u32, _: i32, _: i32, _: i32) callconv(.c) void {
        const self: *PreviewHost = @ptrCast(@alignCast(ctx.?));
        if (layer == @backingInt(types.LayerKind.canvas)) self.uploads += 1;
        if (layer == @backingInt(types.LayerKind.magnifier)) self.magnifier_uploads += 1;
    }

    fn platform(self: *PreviewHost) types.Platform {
        return .{ .context = self, .layer_get = get, .layer_set_box = box, .layer_upload_dirty = upload, .text_measure = measure };
    }
};

test "line and arrow stay distinct in full and split capture toolbars for all stroke styles" {
    const bar = @import("ui/views/capture_bar.zig");
    const palette = @import("ui/theme.zig").UiPalette.from_theme(false);
    const actions = bar.Actions{ .undo = true, .redo = true, .capture_region = true, .platform = &.{} };
    for ([_]i32{ 1200, 360 }) |width| {
        const bounds = types.Rect{ .right = width, .bottom = 900 };
        for (0..9) |stroke| {
            const b = bar.ToolbarLayout.compute(bounds, bounds, 1, false, .{ .groups = .{ .stroke = @intCast(stroke) } }, null);
            const line = b.button_rect(.tool_line) orelse return error.MissingLine;
            const arrow = b.button_rect(.tool_arrow) orelse return error.MissingArrow;
            const undo = b.button_rect(.action_undo) orelse return error.MissingUndo;
            try expect(!line.is_empty() and !arrow.is_empty());
            try equal(line.top, arrow.top);
            try equal(line.right, arrow.left);
            try equal(width == 360, undo.top > arrow.top);
            try expect(bounds.intersect(b.bar_rect).equals(b.bar_rect));
            for (b.buttons, b.button_rects) |button, rect| {
                if (button == .none) continue;
                try expect(b.bar_rect.intersect(rect).equals(rect));
                try equal(button, b.hit_button(rect.left, rect.top));
            }

            // A shared dashed or dotted stroke must never paint the same glyph twice.
            const stride: usize = @intCast(b.bar_rect.width());
            const pixels = try std.testing.allocator.alloc(u32, stride * @as(usize, @intCast(b.bar_rect.height())));
            defer std.testing.allocator.free(pixels);
            bar.render_toolbar(pixels, &b, .none, .none, .none, actions, palette);
            const size: usize = @intCast(b.button);
            for (0..size) |y| {
                const row = (@as(usize, @intCast(line.top - b.bar_rect.top)) + y) * stride;
                const x = row + @as(usize, @intCast(line.left - b.bar_rect.left));
                if (!std.mem.eql(u32, pixels[x..][0..size], pixels[x + size ..][0..size])) break;
            } else return error.IdenticalLineAndArrow;
        }
    }
}

fn click(s: *Session, r: types.Rect) void {
    const x = @divTrunc(r.left + r.right, 2);
    const y = @divTrunc(r.top + r.bottom, 2);
    pointer(s, .down, x, y, 0);
    pointer(s, .up, x, y, 0);
}

test "a fresh capture can draw an arrow directly then switch to line and edit its style" {
    for ([_]i32{ 1200, 360 }) |width| {
        var cfg = config.Config{};
        var s = editor(&cfg, .none);
        defer s.deinit();
        var host = PreviewHost{};
        const platform = host.platform();
        s.platform = &platform;
        s.displays.displays[0].pixel_width = width;
        s.selection.right = width - 20;
        s.dirty_layers = true;
        s.dirty_toolbar = true;
        s.flush_layers();
        try expect(host.toolbar and !host.properties);
        click(&s, s.tb_layout.button_rect(.tool_arrow) orelse return error.MissingArrow);
        try equal(Tool.arrow, s.active_tool);
        try expect(host.properties);
        click(&s, s.tb_layout.action_rect(.variants));
        try equal(9, s.popup.count);
        try equal(3, s.popup.selected);
        click(&s, s.popup.item(7));
        drag(&s, 80, 180, 190, 60, 0);
        try equal(1, s.annotations.items.items.len);
        const arrow = s.annotations.items.items[0];
        try expect(arrow.tool == .arrow and arrow.uniform_arrow and arrow.line_style == .dashed);

        click(&s, s.tb_layout.button_rect(.tool_line) orelse return error.MissingLine);
        try equal(Tool.line, s.active_tool);
        try expect(s.picked_anno == null);
        drag(&s, 80, 300, 190, 60, 0);
        try equal(2, s.annotations.items.items.len);
        try equal(Tool.line, s.annotations.items.items[1].tool);
        click(&s, s.tb_layout.action_rect(.variants));
        try equal(9, s.popup.count);
        try expect(s.popup.selected < 3);
        click(&s, s.popup.item(2));
        try expect(s.annotations.items.items[1].line_style == .dotted);
        try equal(Tool.arrow, s.annotations.items.items[0].tool);
        click(&s, s.tb_layout.button_rect(.tool_arrow) orelse return error.MissingArrow);
        try equal(Tool.arrow, s.active_tool);
        for ([_]Tool{ .line, .arrow }) |tool| {
            s.on_key(&.{ .virtual_key = 0x79, .modifiers = types.MOD_SHIFT, .is_down = true }); // Shift+F10
            for (s.popup.commands[0..s.popup.count], 0..) |command, i| {
                if (command != @import("ui/views/capture_bar.zig").tool_button(tool)) continue;
                click(&s, s.popup.item(@intCast(i)));
                break;
            } else return error.MissingMenuCommand;
            try equal(tool, s.active_tool);
        }
    }
}

test "line and arrow shortcuts select the matching tools and respect remapping" {
    var cfg = config.Config{};
    var s = editor(&cfg, .none);
    defer s.deinit();
    const mods = if (@import("builtin").os.tag == .macos) types.MOD_SUPER else types.MOD_CTRL;
    const line = types.KeyEvent{ .key = .num_3, .virtual_key = '3', .modifiers = mods, .is_down = true };
    const arrow = types.KeyEvent{ .key = .num_4, .virtual_key = '4', .modifiers = mods, .is_down = true };
    s.on_key(&line);
    try equal(Tool.line, s.active_tool);
    s.on_key(&arrow);
    s.on_key(&arrow);
    try equal(Tool.arrow, s.active_tool);
    @import("core/ini.zig").parse(&cfg, "[sniplite]\nbind_line=Ctrl+4\nbind_arrow=Ctrl+3\n");
    s.on_key(&arrow);
    try equal(Tool.line, s.active_tool);
    s.on_key(&line);
    try equal(Tool.arrow, s.active_tool);
}

test "the eyedropper exposes the toolbar area and restores both bars on cancel" {
    var cfg = config.Config{};
    var s = editor(&cfg, .rect);
    defer s.deinit();
    var host = PreviewHost{};
    const platform = host.platform();
    s.platform = &platform;
    s.dirty_layers = true;
    s.dirty_toolbar = true;
    s.flush_layers();
    const r = s.tb_layout.action_rect(.color_sampler);
    try expect(!r.is_empty() and host.toolbar and host.properties);
    drag(&s, r.left + 2, r.top + 2, 0, 0, 0);
    try expect(s.sampling_color and !host.toolbar and !host.properties);
    pointer(&s, .move, r.left, r.top, 0);
    try expect(!s.magnifier_rect.is_empty());
    s.on_key(&.{ .key = .escape, .virtual_key = 27, .is_down = true });
    try expect(!s.sampling_color and host.toolbar and host.properties and s.magnifier_rect.is_empty());
}

const Stitcher = @import("capture/stitcher.zig").Stitcher;

fn page_rows(dst: []u32, width: usize, offset: usize, top: usize, bottom: usize) void {
    for (0..dst.len / width) |i| {
        const row = dst[i * width ..][0..width];
        @memset(row, 0xffffffff);
        if (i < top or i >= dst.len / width - bottom) {
            @memset(row, 0xff123456);
        } else if ((offset + i) % 13 < 6) {
            // Flat cells have identical scanlines that the strip index skips.
            @memset(row[5..24], 0xff000000 | @as(u32, @intCast((offset + i) / 13)));
        }
    }
}

test "small viewport with a fixed upper half and footer scrolls both ways" {
    const w = 80;
    const h = 196;
    var st = try Stitcher.init(std.testing.allocator, w, h);
    defer st.deinit();
    var frame: [w * h]u32 = undefined;
    for ([_]usize{ 15, 43, 67, 43, 15, 0 }) |pos| {
        page_rows(&frame, w, pos, 98, 12);
        try expect(st.feed_frame(&frame, w));
        try expect(!st.feed_frame(&frame, w));
    }
    var expected: [w * (h + 67)]u32 = undefined;
    page_rows(&expected, w, 0, 98, 12);
    try std.testing.expectEqualSlices(u32, &expected, st.result_pixels());
    page_rows(&frame, w, 600, 98, 12);
    try expect(!st.feed_frame(&frame, w) and st.lost);
    try std.testing.expectEqualSlices(u32, &expected, st.result_pixels());
    page_rows(&frame, w, 20, 98, 12);
    try expect(st.feed_frame(&frame, w) and !st.lost);
}

test "a moving scrollbar does not displace the text in a short view" {
    const w = 80;
    const h = 160;
    var st = try Stitcher.init(std.testing.allocator, w, h);
    defer st.deinit();
    var frame: [w * h]u32 = undefined;
    for ([_]usize{ 0, 19, 38, 57 }) |pos| {
        page_rows(&frame, w, pos, 80, 0);
        for (80..h) |y| {
            const from = 85 + pos / 8;
            if (y >= from and y < from + 10) frame[y * w + w - 1] = 0xff00ff00;
        }
        try expect(st.feed_frame(&frame, w));
        try equal(h + pos, st.total_rows());
    }
}

test "a periodic grid without a unique offset does not extend the image" {
    var st = try Stitcher.init(std.testing.allocator, 32, 128);
    defer st.deinit();
    var frame: [128 * 32]u32 = undefined;
    for (0..2) |step| {
        for (0..128) |y| @memset(frame[y * 32 ..][0..32], if ((y + step) % 8 < 4) 0xffffffff else 0xff000000);
        try equal(step == 0, st.feed_frame(&frame, 32));
    }
    try equal(128, st.total_rows());
}

test "moving the crop only moves the mask and export stays inside the crop" {
    var cfg = config.Config{};
    var s = editor(&cfg, .line);
    defer s.deinit();
    var host = PreviewHost{};
    const platform = host.platform();
    s.platform = &platform;
    const pixels = try std.testing.allocator.alloc(u32, 1200 * 900);
    defer std.testing.allocator.free(pixels);
    @memset(pixels, 0xffffffff);
    s.displays.displays[0].pixels_bgra = pixels.ptr;
    s.displays.displays[0].stride_pixels = 1200;
    drag(&s, 100, 200, 640, 0, 0);
    s.trigger_toolbar_button(.tool_line);
    s.flush_layers();
    drag(&s, 180, 200, 0, 0, 0);
    try equal(Tool.none, s.active_tool);
    try expect(s.picked_anno != null);
    pointer(&s, .down, 20, 410, 0);
    try expect(!s.magnifier_rect.is_empty());
    const previews = host.magnifier_uploads;
    try expect(previews > 0);
    const before = host.uploads;
    const rev = s.revision;
    try expect(before > 0);
    try expect(@backingInt(types.LayerKind.canvas) < @backingInt(types.LayerKind.dim_top));
    pointer(&s, .move, 400, 410, 0);
    try expect(host.magnifier_uploads > previews);
    pointer(&s, .up, 400, 410, 0);
    try expect(s.magnifier_rect.is_empty());
    try equal(400, host.dim_left.right);
    try equal(before, host.uploads);
    try expect(s.revision != rev);
    const area = s.canvas_bounds;
    try expect(area.contains(150, 200) and area.width() < 1200);
    try expect(s.canvas_buf[@intCast((200 - area.top) * area.width() + 150 - area.left)] != 0);
    const image = s.build_output_image() orelse return error.MissingImage;
    defer std.testing.allocator.free(image.pixels);
    try equal(700, image.width);
    try equal(780, image.height);
    try expect(image.pixels[180 * 700 + 10] != 0xffffffff);
    try equal(0xffffffff, image.pixels[180 * 700 + 500]);
    drag(&s, 400, 410, -380, 0, 0);
    try equal(before, host.uploads);
    try equal(20, host.dim_left.right);
}

test "the brush grace period leaves crop handles available" {
    var cfg = config.Config{};
    var ms: f64 = 100;
    const host = types.Platform{ .context = &ms, .now_ms = clock };
    var s = editor(&cfg, .pen);
    s.platform = &host;
    defer s.deinit();
    drag(&s, 140, 200, 320, 0, 0);
    ms += 10;
    drag(&s, 20, 410, 260, 0, 0);
    try equal(280, s.selection.left);
    try equal(1, s.annotations.items.items.len);
}

test "rotated shading dims the already composited pixels in an offset band" {
    const rotation = @import("capture/rotation.zig");
    const pixel = @import("graphics/pixel.zig");
    const corners = [_]types.Point{ .{ .x = 160, .y = 100 }, .{ .x = 200, .y = 140 }, .{ .x = 160, .y = 180 }, .{ .x = 120, .y = 140 } };
    var band: [128 * 3]u32 = @splat(0xffffffff);
    const ink = 0xffff3040;
    band[128 + 5] = ink;
    band[128 + 60] = ink;
    var expected: [1]u32 = undefined;
    pixel.dim_row(&expected, &.{ink}, 1);
    rotation.shade(&corners, .{ .left = 100, .top = 139, .right = 220, .bottom = 142 }, &band, 128, 2, 0xff0000);
    try equal(expected[0], band[128 + 5]);
    try equal(ink, band[128 + 60]);
    try equal(0xffffffff, band[128 + 125]);
}

test "spotlight mask follows the crop without covering marks outside it" {
    var cfg = config.Config{};
    var s = editor(&cfg, .line);
    defer s.deinit();
    var host = PreviewHost{};
    const platform = host.platform();
    s.platform = &platform;
    drag(&s, 110, 200, 600, 0, 0);
    s.trigger_toolbar_button(.tool_spot);
    drag(&s, 500, 260, 200, 120, 0);
    drag(&s, 20, 410, 360, 0, 0);
    try equal(380, host.dim_left.right);
    try expect(s.canvas_tracks_selection);
    const r = s.canvas_bounds;
    try expect(r.contains(150, 200) and r.contains(600, 300));
    const preview = @import("graphics/draw.zig").Surface{
        .pixels = s.canvas_buf.ptr,
        .stride = r.width(),
        .origin_x = r.left,
        .origin_y = r.top,
        .clip = r,
    };
    try equal(0, preview.pixel_ptr(150, 280)[0]);
    try expect(preview.pixel_ptr(150, 200)[0] != 0);
    try expect(preview.pixel_ptr(430, 280)[0] != 0);
    try equal(0, preview.pixel_ptr(600, 300)[0]);
}

test "bend a line or arrow, move it, undo twice and straighten it" {
    for ([_]Tool{ .line, .arrow }) |tool| {
        var cfg = config.Config{};
        var s = editor(&cfg, tool);
        defer s.deinit();
        drag(&s, 100, 200, 300, 0, 0);
        drag(&s, 200, 200, 0, 80, 0);
        try equal(1, s.annotations.items.items.len);
        const a = &s.annotations.items.items[0];
        try equal(80, a.bend.y);
        try expect(a.hit_test(250, 290, 1));
        try expect(!a.hit_test(250, 200, 1));
        drag(&s, 250, 290, 15, 20, 0);
        try equal(115, a.start.x);
        try equal(220, a.start.y);
        try equal(80, a.bend.y);
        s.trigger_toolbar_button(.action_undo);
        try equal(100, s.annotations.items.items[0].start.x);
        s.trigger_toolbar_button(.action_undo);
        try equal(0, s.annotations.items.items[0].bend.y);
        s.trigger_toolbar_button(.action_redo);
        s.picked_anno = 0;
        drag(&s, 200, 280, 0, -78, 0);
        try equal(0, s.annotations.items.items[0].bend.y);
        s.trigger_toolbar_button(.action_undo);
        s.picked_anno = 0;
        drag(&s, 200, 280, 12, 30, types.MOD_SHIFT);
        try equal(0, s.annotations.items.items[0].bend.y);
        try equal(0, s.annotations.items.items[0].bend.x);
    }
}

test "a curved line has round caps and no arrowhead" {
    const Annotation = @import("editor/annotation.zig").Annotation;
    var a = Annotation{ .tool = .line, .start = .{ .x = 40, .y = 200 }, .end = .{ .x = 580, .y = 200 }, .bend = .{ .y = -60 }, .color_rgb = 0, .custom_size = 16 };
    try expect(a.hit_test(585, 202, 1));
    try expect(!a.hit_test(517, 194, 1));
    a.tool = .arrow;
    try expect(a.hit_test(517, 194, 1));
}

test "curved line and arrow rendering is invariant under partial repaint" {
    const draw = @import("graphics/draw.zig");
    const annotation = @import("editor/annotation.zig");
    const full = try std.testing.allocator.alloc(u32, 640 * 420);
    defer std.testing.allocator.free(full);
    const parts = try std.testing.allocator.alloc(u32, full.len);
    defer std.testing.allocator.free(parts);
    for ([_]Tool{ .line, .arrow, .arrow }, [_]bool{ false, false, true }) |tool, uniform| for (0..3) |style| {
        @memset(full, 0);
        @memset(parts, 0);
        const a = annotation.Annotation{ .tool = tool, .start = .{ .x = 30, .y = 250 }, .end = .{ .x = 600, .y = 280 }, .bend = .{ .x = 25, .y = -150 }, .alpha = 127, .color_rgb = 0xff0000, .line_style = @fromBackingInt(@intCast(style)), .uniform_arrow = uniform };
        var s = draw.Surface{ .pixels = full.ptr, .stride = 640, .clip = .{ .right = 640, .bottom = 420 } };
        a.render(&s, null, 1, null);
        try expect(std.mem.count(u32, full, &.{0}) < full.len);
        s.pixels = parts.ptr;
        for (0..8) |i| {
            s.clip.left = @intCast(i * 80);
            s.clip.right = s.clip.left + 80;
            a.render(&s, null, 1, null);
        }
        try expect(std.mem.eql(u32, full, parts));
    };
}

test "drawing tool hints use the same name and shortcut as the rectangle" {
    const bar = @import("ui/views/capture_bar.zig");
    const Locale = @import("core/i18n.zig").Locale;
    var cfg = config.Config{};
    var buf: [256]u8 = undefined;
    var expected: [256]u8 = undefined;
    var key: [32]u8 = undefined;
    for ([_]config.Language{ .zh_cn, .zh_tw, .en, .ja, .ko, .fr, .de, .es }) |language| {
        cfg.language = language;
        const locale = Locale{ .language = language };
        for ([_]bar.ToolbarButtonId{ .tool_rect, .tool_text, .tool_number, .tool_line, .tool_arrow }) |id| {
            const action = bar.button_keys[@backingInt(id)];
            const hover = bar.Hover{ .item = .{ .button = id } };
            const name = locale.editor_name(action);
            const shortcut = cfg.editor_label(action, &key);
            const label = if (shortcut.len == 0) name else try std.fmt.bufPrint(&expected, "{s}  {s}", .{ name, shortcut });
            try std.testing.expectEqualStrings(label, hover.label(&cfg, .{}, &buf));
            const binding = &cfg.editor_keys[@backingInt(action) - 1];
            const saved = binding.*;
            binding.key = 0;
            try std.testing.expectEqualStrings(name, hover.label(&cfg, .{ .pin_edit = true }, &buf));
            binding.* = saved;
        }
    }
}
