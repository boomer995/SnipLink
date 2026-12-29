// Frozen desktops are deliberately separate from pin history. Never pass a
// full screen to a history writer, clipboard or peer when saving a crop.
const std = @import("std");
const types = @import("../platform/platform.zig");
const Rotation = @import("rotation.zig").Rotation;
const AnnotationList = @import("../editor/history.zig").AnnotationList;
const Allocator = std.mem.Allocator;

pub const Frame = struct {
    display: types.Display,
    region: types.Rect,
    rotation: Rotation,
    pixels: []u32,
    marks: AnnotationList = .{},
    bytes: usize,

    fn matches(self: *const Frame, d: *const types.Display) bool {
        const a = self.display;
        return a.display_id == d.display_id and a.bounds.equals(d.bounds) and a.scale_factor == d.scale_factor and
            a.pixel_width == d.pixel_width and a.pixel_height == d.pixel_height;
    }

    fn release(self: *Frame, alloc: Allocator) void {
        for (self.marks.items.items) |mark| {
            if (mark.family) |name| alloc.free(std.mem.span(name));
        }
        self.marks.deinit(alloc);
        alloc.free(self.pixels);
    }

    // The preview owns editable copies. Font names borrow the frame until
    // the overlay closes. Browsing cannot insert or evict a frame.
    pub fn preview(self: *const Frame, alloc: Allocator) !AnnotationList {
        var result = AnnotationList{};
        errdefer result.deinit(alloc);
        try result.items.ensureTotalCapacityPrecise(alloc, self.marks.items.items.len);
        for (self.marks.items.items) |mark| result.items.appendAssumeCapacity(try mark.clone(alloc));
        result.next_number = self.marks.next_number;
        return result;
    }

    fn copy(alloc: Allocator, d: *const types.Display, rect: types.Rect, rotation: Rotation, marks: *const AnnotationList) !Frame {
        const src = d.pixels_bgra orelse return error.NoScreen;
        if (d.pixel_width <= 0 or d.pixel_height <= 0 or d.stride_pixels < d.pixel_width or rect.is_empty()) return error.NoScreen;
        const w: usize = @intCast(d.pixel_width);
        const h: usize = @intCast(d.pixel_height);
        const pitch: usize = @intCast(d.stride_pixels);
        if (h > History.budget / 4 / w) return error.TooLarge;
        const pixels = try alloc.alloc(u32, w * h);
        var result: Frame = .{
            .display = .{ .display_id = d.display_id, .scale_factor = d.scale_factor, .bounds = d.bounds, .pixel_width = d.pixel_width, .pixel_height = d.pixel_height, .stride_pixels = d.pixel_width, .pixels_bgra = pixels.ptr },
            .pixels = pixels,
            .region = rect,
            .rotation = rotation,
            .bytes = pixels.len * 4,
        };
        errdefer result.release(alloc);
        for (0..h) |y| @memcpy(pixels[y * w ..][0..w], src[y * pitch ..][0..w]);
        result.marks.next_number = marks.next_number;
        try result.marks.items.ensureTotalCapacityPrecise(alloc, marks.items.items.len);
        for (marks.items.items) |mark| {
            var item = try mark.clone(alloc);
            errdefer item.deinit(alloc);
            if (mark.family) |name| {
                const font = std.mem.span(name);
                item.family = (try alloc.dupeSentinel(u8, font, 0)).ptr;
                result.bytes += font.len + 1;
            }
            result.bytes += @sizeOf(@TypeOf(item)) + item.text_utf8.capacity + item.stroke_points.capacity * @sizeOf(f32);
            result.marks.items.appendAssumeCapacity(item);
        }
        if (result.bytes > History.budget) return error.TooLarge;
        return result;
    }
};

pub const History = struct {
    const budget = 192 * 1024 * 1024;
    const limit = 8;
    frames: [limit]Frame = undefined,
    len: usize = 0,
    bytes: usize = 0,

    fn drop(self: *History, alloc: Allocator) void {
        self.len -= 1;
        const last = &self.frames[self.len];
        self.bytes -= last.bytes;
        last.release(alloc);
    }

    pub fn clear(self: *History, alloc: Allocator) void {
        while (self.len != 0) self.drop(alloc);
    }

    pub fn remember(self: *History, alloc: Allocator, d: *const types.Display, rect: types.Rect, rotation: Rotation, marks: *const AnnotationList) void {
        const frame = Frame.copy(alloc, d, rect, rotation, marks) catch return;
        while (self.len == limit or self.bytes + frame.bytes > budget) self.drop(alloc);
        std.mem.copyBackwards(Frame, self.frames[1..][0..self.len], self.frames[0..self.len]);
        self.frames[0] = frame;
        self.bytes += frame.bytes;
        self.len += 1;
    }

    pub fn count(self: *const History, d: *const types.Display) usize {
        var n: usize = 0;
        for (self.frames[0..self.len]) |*frame| {
            if (frame.matches(d)) n += 1;
        }
        return n;
    }

    // One-based within the active monitor. Zero is the current live capture.
    pub fn at(self: *const History, d: *const types.Display, position: usize) ?*const Frame {
        var n: usize = 0;
        for (self.frames[0..self.len]) |*frame| {
            if (!frame.matches(d)) continue;
            n += 1;
            if (n == position) return frame;
        }
        return null;
    }
};

test "screen history owns packed pixels, marks and fonts and evicts the oldest" {
    const a = std.testing.allocator;
    var history = History{};
    defer history.clear(a);
    var pixels = [_]u32{ 0, 2, 999, 3, 4 };
    const d = types.Display{ .pixel_width = 2, .pixel_height = 2, .stride_pixels = 3, .pixels_bgra = &pixels };
    var marks = AnnotationList{};
    defer marks.deinit(a);
    var name = [_:0]u8{ 'A', 'B' };
    try marks.push(a, .{ .tool = .text, .color_rgb = 1, .family = &name });
    for (0..10) |i| {
        pixels[0] = @intCast(i);
        history.remember(a, &d, .{ .right = 2, .bottom = 2 }, .{}, &marks);
    }
    name[0] = 'C';
    const frame = history.at(&d, 8).?;
    try std.testing.expectEqualSlices(u32, &.{ 2, 2, 3, 4 }, frame.pixels);
    try std.testing.expectEqualStrings("AB", std.mem.span(frame.marks.items.items[0].family.?));
    try std.testing.expect(history.at(&d, 9) == null);
    history.clear(a);
    try std.testing.expectEqual(@as(usize, 0), history.bytes);
}
