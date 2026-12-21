// Application state and discrete actions. Continuous input stays on the
// capture session's direct path.
const std = @import("std");
const ini = @import("ini.zig");
const actions = @import("action.zig");
const types = @import("../platform/platform.zig");
const config = @import("config.zig");
const prefs_schema = @import("../ui/preferences.zig");
const prefs_ui = @import("../ui/views/preferences.zig");
const overlay = @import("../capture/session.zig");
const stitcher = @import("../capture/stitcher.zig");
const gif_enc = @import("../record/gif.zig");

pub const CoreState = struct {
    platform: types.Platform,
    cfg: config.Config,
    schema_builder: prefs_schema.SchemaBuilder,
    prefs: prefs_ui.PrefsUi,
    session: overlay.OverlaySession,
    baseline: config.Config = undefined,
    active_stitcher: ?stitcher.Stitcher = null,
    active_gif: ?(if (@import("features").record) gif_enc.GifEncoder else void) = null,

    // A completed capture only touches the INI if a persistent tool changed.
    pub fn store(self: *CoreState) void {
        if (save_config_file(self)) self.baseline = self.cfg;
    }
};

// Use the same document for loading, saving and moving settings. Host code
// owns path resolution, encoding and atomic replacement. The core only edits
// keys changed since the previous successful write.
pub const max_ini = 1024 * 1024;

pub fn valid(utf8: [*]const u8, size: usize) bool {
    return size <= max_ini and ini.valid(utf8[0..size]);
}

pub const Document = struct {
    path: [1024]u8 = undefined,
    bytes: []u8 = undefined,

    pub fn read(self: *Document, plat: *const types.Platform) bool {
        const get_path = plat.config_path orelse return false;
        const read_file = plat.config_read orelse return false;
        const len = get_path(plat.context, &self.path, self.path.len - 1);
        if (len == 0 or len >= self.path.len) return false;
        self.path[len] = 0;
        var n: usize = 0;
        const bytes = read_file(@ptrCast(&self.path), &n) orelse return false;
        if (!valid(bytes, n)) {
            std.c.free(bytes);
            return false;
        }
        self.bytes = bytes[0..n];
        return true;
    }

    pub fn deinit(self: *Document) void {
        std.c.free(self.bytes.ptr);
    }
};

fn load_config_file(plat: *const types.Platform, cfg: *config.Config) void {
    var doc: Document = .{};
    if (!doc.read(plat)) return;
    defer doc.deinit();
    if (doc.bytes.len != 0) ini.parse(cfg, doc.bytes);
}

pub fn save_config_file(state: *CoreState) bool {
    const replace = state.platform.config_replace orelse return false;
    var doc: Document = .{};
    if (!doc.read(&state.platform)) return false;
    defer doc.deinit();
    const temp = std.heap.c_allocator.alloc(u8, @min(max_ini, doc.bytes.len + 16384)) catch return false;
    defer std.heap.c_allocator.free(temp);
    const merged = ini.merge(&state.cfg, &state.baseline, doc.bytes, temp) catch return false;
    if (std.mem.eql(u8, doc.bytes, merged)) return true;
    if (!replace(@ptrCast(&doc.path), merged.ptr, merged.len)) return false;
    // The first edit can move an imported preview to the regular INI.
    refresh_config_path(state);
    return true;
}

// Initialize large structs field by field so the binary doesn't carry empty
// path buffers or an entire widget array as static data.
pub fn init_defaults(dst: anytype) void {
    const T = @TypeOf(dst.*);
    inline for (comptime std.meta.fieldNames(T)) |name| {
        @field(dst, name) = @field(T{}, name);
    }
}

pub fn load_settings(state: *CoreState, reload: bool) void {
    var cfg: config.Config = undefined;
    init_defaults(&cfg);
    if (reload) {
        cfg.system_language = state.cfg.system_language;
        cfg.system_dark = state.cfg.system_dark;
        cfg.pictures = state.cfg.pictures;
    }
    load_config_file(&state.platform, &cfg);
    if (reload) {
        // A different INI may contain an obsolete login setting. Only
        // explicit changes in Preferences should modify the OS login item.
        cfg.autostart = state.cfg.autostart;
        @memset(&state.session.temporary, @splat(0));
    }
    state.cfg = cfg;
    state.baseline = cfg;
    refresh_config_path(state);
}

fn refresh_config_path(state: *CoreState) void {
    if (state.platform.config_path) |path_fn| {
        const len = path_fn(state.platform.context, &state.prefs.config_path, state.prefs.config_path.len);
        state.prefs.config_path[if (len < state.prefs.config_path.len) len else 0] = 0;
    }
}

pub fn dispatch(state: *CoreState, action: actions.Action) void {
    run(state, action, false);
}

fn run(state: *CoreState, action: actions.Action, from_hotkey: bool) void {
    if (!@import("features").ocr and (action == .ocr_show or action == .ocr_copy)) return;
    if (!@import("features").record and (action == .record_screen or action == .record_gif)) return;
    if ((action == .record_screen or action == .record_gif) and !state.platform.can_record()) return;
    state.session.stream.push(.{ .kind = .action, .detail = @intCast(@backingInt(action)) });
    switch (action) {
        .capture => _ = state.session.begin(.edit),
        .quick_capture => state.session.quick_capture(),
        .color_pick => _ = state.session.begin(.picker),
        .ocr_show => _ = state.session.begin(.ocr_show),
        .ocr_copy => _ = state.session.begin(.ocr_copy),
        .long_capture => _ = state.session.begin(.long),
        .copy_selection => _ = state.session.begin(.copy),
        .record_screen => _ = state.session.begin(.record),
        .record_gif => _ = state.session.begin(.gif),
        .toggle_pins => state.session.toggle_pins(),
        .open_settings => {
            if (state.platform.settings_show) |show_fn| show_fn(state.platform.context);
        },
        .quit => {
            state.session.cancel();
            if (state.platform.request_quit) |quit_fn| {
                quit_fn(state.platform.context);
            }
        },
        .pin_clipboard => if (state.platform.pin_clipboard) |pin| pin(state.platform.context, !from_hotkey),
        .size_capture => state.session.begin_sized(),
        .restore_pin => _ = state.session.recall(.restore),
        .close_pins => if (state.platform.pin_close_all) |close| close(state.platform.context),
        .save_screen, .save_window => if (state.platform.quick_save) |save| save(action == .save_window),
    }
}

pub fn hotkey(state: *CoreState, slot: u32) void {
    if (!actions.global_available(slot) or state.session.is_active()) return;
    state.session.stream.push(.{ .kind = .hotkey, .detail = slot });
    const binding: config.HotkeySlot = @fromBackingInt(@intCast(slot));
    // Only an explicit global shortcut toggles recording. Menu actions still start it.
    if (binding == .record) {
        if (state.platform.record_state) |status| {
            if (status() > 0) {
                if (state.platform.record_command) |command| command(true);
                return;
            }
        }
    }
    if (actions.command(binding)) |action| run(state, action, true);
}
