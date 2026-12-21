const std = @import("std");
const types = @import("../platform/platform.zig");

pub const CaptureAction = enum(u32) { cancel, copy, pin, save, text, view, failure };
// Global hotkey actions dispatched from platform to core.
pub const Action = enum(c_int) {
    capture = 0,
    quick_capture = 1,
    pin_clipboard = 2,
    toggle_pins = 3,
    color_pick = 4,
    long_capture = 5,
    ocr_show = 6,
    ocr_copy = 7,
    open_settings = 8,
    quit = 9,
    copy_selection = 10,
    record_screen = 11,
    record_gif = 12,
    save_screen = 13,
    save_window = 14,
    close_pins = 15,
    size_capture = 16,
    restore_pin = 17,
};

// The helper shortcut belongs to the host; the public CLI ABI remains at 13 slots.
pub const CLI_HOTKEY_COUNT = 13;
pub const HOTKEY_COUNT = CLI_HOTKEY_COUNT + 1;
pub const TemporaryKeys = [HOTKEY_COUNT][32]u8;

pub const HotkeySlot = enum(usize) {
    capture = 0,
    copy_selection = 1,
    quick_save = 2,
    pin = 3,
    toggle_pins = 4,
    color_pick = 5,
    record = 6,
    ocr = 7,
    ocr_copy = 8,
    long_shot = 9,
    save_window = 10,
    size_capture = 11,
    restore_pin = 12,
    clipboard_history = CLI_HOTKEY_COUNT,

    // Editor shortcuts follow the global slots and remain optional.
    pub fn required(index: usize) bool {
        if (index >= HOTKEY_COUNT) return false;
        return switch (@as(HotkeySlot, @fromBackingInt(index))) {
            .record => @import("features").record,
            else => false,
        };
    }
};

// Keep slot numbers stable when sharing one INI across editions.
const features = @import("features");

pub fn global_available(index: usize) bool {
    if (index >= HOTKEY_COUNT) return false;
    return switch (@as(HotkeySlot, @fromBackingInt(index))) {
        .record => features.record,
        .ocr, .ocr_copy => features.ocr,
        else => true,
    };
}

pub fn editor_available(index: usize) bool {
    if (index >= EDITOR_COUNT) return false;
    return switch (@as(EditorAction, @fromBackingInt(@intCast(index + 1)))) {
        .record, .gif => features.record,
        .ocr, .ocr_copy => features.ocr,
        else => true,
    };
}

pub fn page_available(index: usize) bool {
    return switch (index) {
        3 => features.record,
        5, 10 => features.ocr,
        8 => features.update,
        else => index <= 9,
    };
}

pub const DEFAULT_HOTKEYS: [HOTKEY_COUNT][]const u8 = .{
    "Alt+W",
    "None",
    "Shift+F1",
    "F3",
    "Shift+F3",
    "None",
    "Ctrl+Shift+R",
    "Alt+C",
    "Shift+F4",
    "None",
    "None",
    "None",
    "None",
    "Alt+Shift+V",
};

// The first spelling of each virtual key is the one written by sniplite.
pub const Hotkey = extern struct {
    key: u32 = 0,
    modifiers: u32 = 0,

    const names = [_][]const u8{ "Ctrl", "Alt", "Shift", "Cmd" };
    const masks = [_]u32{ types.MOD_CTRL, types.MOD_ALT, types.MOD_SHIFT, types.MOD_SUPER };
    const special = [_]struct { []const u8, u8 }{
        .{ "PrtSc", 44 },    .{ "PrintScreen", 44 }, .{ "Print", 44 },
        .{ "Insert", 45 },   .{ "Ins", 45 },         .{ "Delete", 46 },
        .{ "Del", 46 },      .{ "Home", 36 },        .{ "End", 35 },
        .{ "PgUp", 33 },     .{ "PageUp", 33 },      .{ "PgDn", 34 },
        .{ "PageDown", 34 }, .{ "Pause", 19 },       .{ "ScrollLock", 145 },
        .{ "Space", 32 },    .{ "Tab", 9 },          .{ "`", 192 },
        .{ "Up", 38 },       .{ "Down", 40 },        .{ "Left", 37 },
        .{ "Right", 39 },
    };

    pub fn parse(text: []const u8) ?Hotkey {
        if (text.len == 0 or std.ascii.eqlIgnoreCase(text, "None") or std.ascii.eqlIgnoreCase(text, "off")) return .{};
        var hk: Hotkey = .{};
        var keys = std.mem.splitScalar(u8, text, '+');
        while (keys.next()) |part| {
            if (hk.key != 0) return null;
            const key = std.mem.trim(u8, part, " \t");
            if (key.len == 1 and std.ascii.isAlphanumeric(key[0])) {
                hk.key = std.ascii.toUpper(key[0]);
            } else if (key.len == 4 and std.ascii.eqlIgnoreCase(key[0..3], "Num") and std.ascii.isDigit(key[3])) {
                hk.key = 0x60 + (key[3] - '0');
            } else if (key.len >= 2 and std.ascii.toUpper(key[0]) == 'F') {
                const number = std.fmt.parseInt(u32, key[1..], 10) catch return null;
                if (number < 1 or number > 24) return null;
                hk.key = 0x6F + number;
            } else {
                for (special) |pair| {
                    if (std.ascii.eqlIgnoreCase(pair[0], key)) {
                        hk.key = pair[1];
                        break;
                    }
                } else for (names, masks) |name, mask| {
                    if (std.ascii.eqlIgnoreCase(name, key) or
                        (mask == types.MOD_SUPER and std.ascii.eqlIgnoreCase(key, "Win")) or
                        (mask == types.MOD_ALT and std.ascii.eqlIgnoreCase(key, "Option")) or
                        (mask == types.MOD_CTRL and std.ascii.eqlIgnoreCase(key, "Control")))
                    {
                        if (hk.modifiers & mask != 0) return null;
                        hk.modifiers |= mask;
                        break;
                    }
                } else return null;
            }
        }
        if (hk.key == 0) return null;
        return hk;
    }

    // Match the 1.x recorder. Do not grab everyday typing in other apps.
    // Explicit INI and command line bindings keep their existing semantics.
    pub fn record_global(self: Hotkey, buf: *[32]u8) ?[]const u8 {
        if (self.modifiers == types.MOD_NONE) switch (self.key) {
            0x70...0x87, 0x60...0x69 => {}, // F1–F24 and the numeric keypad
            19, 44, 145, 192 => {}, // Pause, Print Screen, Scroll Lock, backtick
            33...36, 45, 46 => {}, // Page Up/Down, End, Home, Insert, Delete
            else => return null,
        };
        return self.label(buf);
    }

    // Keep stored bindings platform-neutral so conflict checks use one spelling.
    pub fn display(text: []const u8, buf: *[32]u8) []const u8 {
        if (@import("builtin").os.tag != .macos) return text;
        const pos = std.mem.indexOf(u8, text, "Alt+") orelse return text;
        return std.fmt.bufPrint(buf, "{s}Option{s}", .{ text[0..pos], text[pos + 3 ..] }) catch text;
    }

    pub fn label(self: Hotkey, buf: *[32]u8) ?[]const u8 {
        if (self.key == 0) return "None";
        var n: usize = 0;
        for (names, masks) |name, mask| {
            if (self.modifiers & mask == 0) continue;
            @memcpy(buf[n..][0..name.len], name);
            n += name.len;
            buf[n] = '+';
            n += 1;
        }
        switch (self.key) {
            'A'...'Z', '0'...'9' => {
                buf[n] = @intCast(self.key);
                n += 1;
            },
            0x60...0x69 => {
                @memcpy(buf[n..][0..3], "Num");
                buf[n + 3] = @intCast(self.key - 0x60 + '0');
                n += 4;
            },
            0x70...0x87 => n += (std.fmt.bufPrint(buf[n..], "F{d}", .{self.key - 0x6F}) catch unreachable).len,
            else => for (special) |pair| {
                if (self.key == pair[1]) {
                    @memcpy(buf[n..][0..pair[0].len], pair[0]);
                    n += pair[0].len;
                    break;
                }
            } else return null,
        }
        return buf[0..n];
    }
};

// Global hotkeys and in-editor bindings live in separate namespaces.
pub const EditorAction = enum(u8) {
    none,
    copy,
    save,
    pin,
    ocr,
    ocr_copy,
    long,
    record,
    gif,
    size,
    undo,
    redo,
    all,
    rect,
    ellipse,
    line,
    arrow,
    pen,
    marker,
    mosaic,
    text,
    number,
    spot,
    lens,
    color,
};

pub const EDITOR_NAMES = [_][]const u8{
    "copy", "save",    "pin",  "ocr",   "ocr_copy", "scroll", "record", "gif",  "size",   "undo",      "redo",    "monitor",
    "rect", "ellipse", "line", "arrow", "pen",      "marker", "mosaic", "text", "number", "spotlight", "magnify", "color",
};
pub const EDITOR_COUNT = EDITOR_NAMES.len;

fn ctrl(key: u32) Hotkey {
    return .{ .key = key, .modifiers = types.MOD_CTRL };
}

fn ctrl_shift(key: u32) Hotkey {
    return .{ .key = key, .modifiers = types.MOD_CTRL | types.MOD_SHIFT };
}

pub const DEFAULT_EDITOR_KEYS = [EDITOR_COUNT]Hotkey{
    ctrl('C'),       ctrl('S'),       ctrl('T'), ctrl('O'), ctrl_shift('C'), ctrl('L'),
    ctrl_shift('R'), ctrl_shift('G'), ctrl('R'), ctrl('Z'), ctrl('Y'),       ctrl('A'),
    ctrl('1'),       ctrl('2'),       ctrl('3'), ctrl('4'), ctrl('5'),       ctrl('6'),
    ctrl('7'),       ctrl('8'),       ctrl('9'), .{},       .{},             .{ .key = 'C' },
};

// Keep navigation, IME input and window commands out of the editable set.
pub fn editor_key(key: u32, mods: u32) ?Hotkey {
    var hk = Hotkey{ .key = key, .modifiers = mods };
    if (key == 0 and mods == 0) return hk;
    if (mods & types.MOD_SUPER != 0) {
        if (@import("builtin").os.tag != .macos or mods & types.MOD_CTRL != 0) return null;
        hk.modifiers = (mods & ~types.MOD_SUPER) | types.MOD_CTRL;
    }
    if (key == 0x79 or (key == 0x73 and mods & types.MOD_ALT != 0)) return null;
    if (key >= 0x70 and key <= 0x87) return hk;
    if (key > 127 or !std.ascii.isAlphanumeric(@intCast(key))) return null;
    if (hk.modifiers & (types.MOD_CTRL | types.MOD_ALT) != 0) return hk;
    if (mods != 0 or key < 'A' or key > 'Z') return null;
    return switch (key) {
        'W', 'A', 'S', 'D' => null,
        else => hk,
    };
}

// Internal commands and tests use the normalized key enum without a physical key.
fn synthetic_key(code: types.KeyCode) u32 {
    return switch (code) {
        .a => 'A',
        .c => 'C',
        .d => 'D',
        .g => 'G',
        .l => 'L',
        .o => 'O',
        .r => 'R',
        .s => 'S',
        .t => 'T',
        .w => 'W',
        .y => 'Y',
        .z => 'Z',
        .num_1, .num_2, .num_3, .num_4, .num_5, .num_6, .num_7, .num_8, .num_9 => @intCast('1' + @backingInt(code) - @backingInt(types.KeyCode.num_1)),
        else => 0,
    };
}

pub fn editor_binding(bindings: *const [EDITOR_COUNT]Hotkey, event: *const types.KeyEvent) EditorAction {
    const synthetic = event.virtual_key == 0;
    const key = if (synthetic) synthetic_key(event.key) else event.virtual_key;
    if (key == 0) return .none;
    const mods = if (synthetic and event.modifiers & types.MOD_SUPER != 0)
        (event.modifiers & ~types.MOD_SUPER) | types.MOD_CTRL
    else
        event.modifiers;
    const hk = editor_key(key, mods) orelse return .none;
    const keys = if (synthetic) &DEFAULT_EDITOR_KEYS else bindings;
    for (keys, 0..) |binding, i| {
        if (std.meta.eql(binding, hk) and editor_available(i)) return @fromBackingInt(@intCast(i + 1));
    }
    if (std.meta.eql(hk, ctrl_shift('Z')) and std.meta.eql(keys[@backingInt(EditorAction.redo) - 1], ctrl('Y'))) return .redo;
    return .none;
}

// The native hosts dispatch helper commands directly, outside the capture core.
pub fn command(slot: HotkeySlot) ?Action {
    return switch (slot) {
        .capture => .capture,
        .copy_selection => .copy_selection,
        .quick_save => .save_screen,
        .pin => .pin_clipboard,
        .toggle_pins => .toggle_pins,
        .color_pick => .color_pick,
        .record => .record_screen,
        .ocr => .ocr_show,
        .ocr_copy => .ocr_copy,
        .long_shot => .long_capture,
        .save_window => .save_window,
        .size_capture => .size_capture,
        .restore_pin => .restore_pin,
        .clipboard_history => null,
    };
}
