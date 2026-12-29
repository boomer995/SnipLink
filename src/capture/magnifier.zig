const std = @import("std");
const types = @import("../platform/platform.zig");
const pixel = @import("../graphics/pixel.zig");
const draw = @import("../graphics/draw.zig");
const ui_style = @import("../ui/theme.zig");
const text_draw = @import("../graphics/text.zig");
const Locale = @import("../core/i18n.zig").Locale;

const Rect = types.Rect;
const px = @import("../ui/metrics.zig").px;
const box = @import("../ui/layout.zig").box;

pub fn place(cursor: types.Point, bounds: Rect, scale: f32, picker: bool, sampling: bool, history: bool) Rect {
    const cell = @max(px(if (picker) 6 else 5, scale), 3);
    const w = 25 * cell + 2;
    const h = 19 * cell + 2 + px(if (picker or history) 64 else 46, scale);
    // The sampler points down and left. Keep its handle clear at either edge.
    const gap = px(if (picker or sampling) 32 else 18, scale);
    const x = if (cursor.x + gap + w <= bounds.right) cursor.x + gap else @max(0, cursor.x - gap - w);
    const y = if (cursor.y + gap + h <= bounds.bottom) cursor.y + gap else @max(0, cursor.y - gap - h);
    return box(x, y, w, h);
}

pub const PickerInfo = struct {
    copied: []const u8,
    lang: u32,
};

pub fn color_label(buf: []u8, rgb: u32, hex: bool) []const u8 {
    if (hex) {
        buf[0] = '#';
        buf[1..7].* = pixel.hex_rgb(rgb);
        return buf[0..7];
    }
    return std.fmt.bufPrint(buf, "{d}, {d}, {d}", .{ rgb >> 16 & 255, rgb >> 8 & 255, rgb & 255 }) catch unreachable;
}

// The picker shares the magnifier grid and adds both color codes and copy feedback.
pub fn render_magnifier(
    pixels_buf: []u32,
    box_w: i32,
    box_h: i32,
    source: *const types.Display,
    sample_point: types.Point,
    display_point: types.Point,
    scale: f32,
    show_hex: bool,
    picker: ?PickerInfo,
    history: []const u8,
    platform: ?*const types.Platform,
) void {
    if (box_w <= 0 or box_h <= 0) return;
    const screen_pixels = source.pixels_bgra orelse return;
    const screen_stride: usize = @intCast(source.stride_pixels);

    @memset(pixels_buf[0..@intCast(box_w * box_h)], 0);
    const full_rect = Rect{ .left = 0, .top = 0, .right = box_w, .bottom = box_h };
    const surf = draw.Surface{ .pixels = pixels_buf.ptr, .stride = box_w, .clip = full_rect };

    const footer_h: i32 = @intFromFloat(@round((if (picker != null or history.len > 0) @as(f32, 64) else 46) * scale));
    const grid_h = @max(box_h - footer_h - 2, 19);
    const cells_x: i32 = 25;
    const cells_y: i32 = 19;
    const cell_w = @max(@divTrunc(box_w - 2, cells_x), 3);
    const cell_h = @max(@divTrunc(grid_h, cells_y), 3);
    const half_x = @divTrunc(cells_x, 2);
    const half_y = @divTrunc(cells_y, 2);

    var cy: i32 = 0;
    while (cy < cells_y) : (cy += 1) {
        const sy = @max(0, @min(sample_point.y + (cy - half_y), source.pixel_height - 1));
        const src_row = screen_pixels + @as(usize, @intCast(sy)) * screen_stride;
        const py0 = 1 + cy * cell_h;
        if (py0 >= grid_h) break;

        var cx: i32 = 0;
        while (cx < cells_x) : (cx += 1) {
            const sx = @max(0, @min(sample_point.x + (cx - half_x), source.pixel_width - 1));
            const sample = src_row[@intCast(sx)] | 0xFF000000;
            const px0 = 1 + cx * cell_w;
            const span = @min(cell_w, box_w - px0);
            if (span <= 0) break;
            pixel.fill_solid_span(surf.pixel_ptr(px0, py0), @intCast(span), sample);
        }

        const first_row = surf.pixel_ptr(0, py0);
        const row_len: usize = @intCast(box_w);
        var ry: i32 = 1;
        while (ry < cell_h and py0 + ry <= grid_h) : (ry += 1) {
            @memcpy(surf.pixel_ptr(0, py0 + ry)[0..row_len], first_row[0..row_len]);
        }
    }

    const cx_left = 1 + half_x * cell_w;
    const cx_right = cx_left + cell_w;
    const cy_top = 1 + half_y * cell_h;
    const cy_bot = cy_top + cell_h;

    draw.fill_rect_alpha(&surf, .{ .left = 0, .top = cy_top, .right = cx_left, .bottom = cy_bot }, ui_style.selection_rgb, 110);
    draw.fill_rect_alpha(&surf, .{ .left = cx_right, .top = cy_top, .right = box_w, .bottom = cy_bot }, ui_style.selection_rgb, 110);
    draw.fill_rect_alpha(&surf, .{ .left = cx_left, .top = 0, .right = cx_right, .bottom = cy_top }, ui_style.selection_rgb, 110);
    draw.fill_rect_alpha(&surf, .{ .left = cx_left, .top = cy_bot, .right = cx_right, .bottom = grid_h }, ui_style.selection_rgb, 110);
    draw.draw_frame(&surf, .{ .left = cx_left, .top = cy_top, .right = cx_right, .bottom = cy_bot }, 1, 0xFFFFFF, 255);

    const footer_rect = Rect{ .left = 0, .top = grid_h + 1, .right = box_w, .bottom = box_h };
    draw.fill_rect(&surf, footer_rect, 0x1E1E1E);

    const center_px = screen_pixels[@as(usize, @intCast(sample_point.y)) * screen_stride + @as(usize, @intCast(sample_point.x))];
    const sample_rgb = center_px & 0xffffff;

    const pad_x: i32 = @intFromFloat(@round(8.0 * scale));
    const line1_y = grid_h + @as(i32, @intFromFloat(@round(4.0 * scale)));
    const line2_y = grid_h + @as(i32, @intFromFloat(@round(22.0 * scale)));

    var pos_buf: [32]u8 = undefined;
    const pos_str = if (picker != null)
        color_label(&pos_buf, sample_rgb, true)
    else
        std.fmt.bufPrint(&pos_buf, "{d}, {d}", .{ display_point.x, display_point.y }) catch "";
    text_draw.render_native_text(&surf, platform, pad_x, line1_y, 12.0 * scale, false, pos_str, if (picker != null and show_hex) 0x87C8FF else 0xEAEAEA, 255, false);

    const sw_sz: i32 = @intFromFloat(@round(11.0 * scale));
    const sw_box = Rect{ .left = pad_x, .top = line2_y + 2, .right = pad_x + sw_sz, .bottom = line2_y + 2 + sw_sz };
    draw.fill_rect(&surf, sw_box, sample_rgb);
    draw.draw_frame(&surf, sw_box, 1, 0xFFFFFF, 220);

    var col_buf: [32]u8 = undefined;
    const prefix = if (picker != null) "RGB  " else "";
    @memcpy(col_buf[0..prefix.len], prefix);
    const value = color_label(col_buf[prefix.len..], sample_rgb, picker == null and show_hex);
    const col_str = col_buf[0 .. prefix.len + value.len];
    text_draw.render_native_text(&surf, platform, sw_box.right + @as(i32, @intFromFloat(@round(6.0 * scale))), line2_y, 12.0 * scale, false, col_str, if (picker != null and !show_hex) 0x87C8FF else 0xEAEAEA, 255, false);
    if (picker) |info| {
        var msg: [64]u8 = undefined;
        const l = Locale.from_id(info.lang);
        const copied = l.tr(.copied);
        const hint = if (info.copied.len != 0)
            std.fmt.bufPrint(&msg, "{s}  {s}", .{ copied, info.copied }) catch ""
        else
            l.tr(.click_to_copy_esc_to);
        text_draw.render_native_text(&surf, platform, pad_x, grid_h + px(40, scale), 11.0 * scale, false, hint, 0xDDDDDD, 255, false);
    } else if (history.len != 0) {
        text_draw.render_native_text(&surf, platform, pad_x, grid_h + px(40, scale), 11.0 * scale, true, history, 0x87C8FF, 255, false);
    }

    draw.draw_frame(&surf, full_rect, 1, 0x101010, 255);
}
