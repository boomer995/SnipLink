const std = @import("std");
const config = @import("core/config.zig");
const ini = @import("core/ini.zig");
const Prefs = @import("ui/views/preferences.zig").PrefsUi;
const expect = std.testing.expect;
const equal = std.testing.expectEqualStrings;
const record = @backingInt(config.HotkeySlot.record);
const pick = @backingInt(config.HotkeySlot.color_pick);

test "legacy empty record binding wins conflicts and repairs the INI on save" {
    for ([_][]const u8{ "", "record_hotkey=None\n", "record_hotkey=off\n", "record_hotkey=\n", "record_hotkey=invalid\n" }) |line| {
        var text: [256]u8 = undefined;
        const original = try std.fmt.bufPrint(&text, "[sniplite]\npick_hotkey=Shift+Ctrl+R\n{s}custom=keep\n", .{line});
        var cfg = config.Config{};
        ini.parse(&cfg, original);
        try equal("Ctrl+Shift+R", cfg.hotkey_slice(record));
        try equal("None", cfg.hotkey_slice(pick));
        var buf: [4096]u8 = undefined;
        const saved = try ini.merge(&cfg, &cfg, original, &buf);
        try expect(std.mem.indexOf(u8, saved, "pick_hotkey=None") != null);
        try expect(std.mem.indexOf(u8, saved, "record_hotkey=Ctrl+Shift+R") != null);
        try expect(std.mem.indexOf(u8, saved, "custom=keep") != null);
    }
}

test "required hotkeys cancel clearing, optional shortcuts still clear" {
    var cfg = config.Config{};
    ini.parse(&cfg, "[sniplite]\nrecord_hotkey=F9\npick_hotkey=Ctrl+Shift+R\n");
    var ui = Prefs{};
    var changed = false;
    for ([_]u32{ 27, 8 }) |key| {
        ui.recording_hk_slot = record;
        try expect(ui.on_key(&cfg, key, 0, &changed));
        try expect(!changed and ui.recording_hk_slot == -1);
        try equal("F9", cfg.hotkey_slice(record));
    }
    ui.recording_hk_slot = pick;
    try expect(ui.on_key(&cfg, 27, 0, &changed) and changed);
    try equal("None", cfg.hotkey_slice(pick));
    ui.recording_hk_slot = record;
    try expect(ui.on_key(&cfg, 0x79, 0, &changed) and changed);
    try equal("F10", cfg.hotkey_slice(record));
    cfg.restore_page_defaults(6);
    try equal("Ctrl+Shift+R", cfg.hotkey_slice(record));
}

test "recording toolbar is visible and excluded by default, hiding retains the capture choice" {
    var cfg = config.Config{};
    try expect(cfg.rec_toolbar and !cfg.rec_include_toolbar);
    ini.parse(&cfg, "[sniplite]\nrec_toolbar=0\nrec_include_toolbar=1\n");
    try expect(!cfg.rec_toolbar and cfg.rec_include_toolbar);
    var ui = Prefs{ .active_page = 3 };
    ui.layout(&cfg, &.{}, 900, 1200, 1);
    for (ui.widgets[0..ui.widget_count], 0..) |widget, i| {
        if (widget.id != .rec_include_toolbar) continue;
        try expect(!widget.enabled and ui.widgets[i + 1].kind == .help);
        var changed = false;
        _ = ui.on_mouse(&cfg, .down, widget.rect.left + 1, widget.rect.top + 1, 0, 0, &changed);
        try expect(!changed and cfg.rec_include_toolbar);
        cfg.restore_page_defaults(3);
        try expect(cfg.rec_toolbar and !cfg.rec_include_toolbar);
        return;
    }
    return error.MissingCheckbox;
}

test "only required global fields have a nonempty binding hint to the right" {
    var cfg = config.Config{};
    var ui = Prefs{ .active_page = 6 };
    for ([_]f32{ 1, 1.5, 2 }) |scale| {
        ui.layout(&cfg, &.{}, @intFromFloat(714 * scale), @intFromFloat(575 * scale), scale);
        var global: usize = 0;
        for (ui.widgets[0..ui.widget_count], 0..) |widget, i| {
            if (widget.kind != .hotkey) continue;
            if (global >= config.HOTKEY_COUNT) break;
            const next = ui.widgets[i + 1];
            if (config.HotkeySlot.required(global)) {
                try expect(next.kind == .help and next.hint.len > 0);
                try expect(next.rect.left >= widget.rect.right and next.rect.right < ui.last_width);
                var changed = false;
                _ = ui.on_mouse(&cfg, .move, next.rect.left + 1, next.rect.top + 1, 0, 0, &changed);
                try expect(ui.hovered_help_idx == i + 1);
            } else try expect(next.kind != .help or next.rect.top >= widget.rect.bottom);
            global += 1;
        }
        try expect(global == config.HOTKEY_COUNT);
    }
}

test "the capture editor recording key remains optional" {
    var cfg = config.Config{};
    const index = @backingInt(config.EditorAction.record) - 1;
    var ui = Prefs{ .recording_hk_slot = config.HOTKEY_COUNT + index };
    var changed = false;
    try expect(ui.on_key(&cfg, 8, 0, &changed) and changed);
    try expect(cfg.editor_keys[index].key == 0);
    try equal("Ctrl+Shift+R", cfg.hotkey_slice(record));
}

test "OCR providers preserve explicit model, language and precision across upgrades" {
    if (!@import("features").ocr) return;
    _ = @import("capture/ocr_http.zig");
    const original = "[sniplite]\nocr_enabled=1\nocr_preserve_table=1\n";
    var cfg = config.Config{};
    ini.parse(&cfg, original);
    try expect(cfg.ocr_engine == 0 and cfg.ocr_language == 0);
    const base = cfg;
    cfg.ocr_engine = 1;
    cfg.ocr_language = 4;
    cfg.ocr_accurate = false;
    var buf: [4096]u8 = undefined;
    const saved = try ini.merge(&cfg, &base, original, &buf);
    var loaded = config.Config{};
    ini.parse(&loaded, saved);
    try expect(loaded.ocr_engine == 1 and loaded.ocr_language == 4 and !loaded.ocr_accurate);
    ini.parse(&loaded, "[sniplite]\nocr_engine=unknown\nocr_language=bad\n");
    try expect(loaded.ocr_engine < 7 and loaded.ocr_language < 9);
}

test "only cloud OCR offers a key field and provider switching isolates credentials" {
    if (!@import("features").ocr) return;
    var cfg = config.Config{};
    var ui = Prefs{ .active_page = 5 };
    for ([_]f32{ 1, 1.5, 2 }) |scale| {
        for ([_]u8{ 0, 1, 2, 3, 4, 5, 6, 0 }) |engine| {
            cfg.ocr_engine = engine;
            ui.ocr_state = if (engine <= 2) 1 else 4;
            ui.layout(&cfg, &.{}, @intFromFloat(714 * scale), @intFromFloat(575 * scale), scale);
            const field = ui.native_field_rect();
            if (engine < 5) {
                try expect(ui.field == .none and field.is_empty());
            } else {
                try expect(@backingInt(ui.field) == 25 + @as(u32, engine));
                try expect(field.width() > 100 and field.height() > 0);
            }
            var seen = false;
            for (ui.widgets[0..ui.widget_count]) |widget| {
                if (widget.id == .ocr_engine) {
                    try expect(widget.choices.len == 7 and widget.choice_idx == engine);
                    try equal("PP-OCRv6 Tiny", widget.choices[0]);
                    seen = true;
                } else if (widget.id == .ocr_language) {
                    try expect(widget.choices.len == 9);
                } else if (widget.id == .clear_ocr_key) {
                    try expect(engine >= 5 and widget.rect.left >= field.right);
                }
            }
            try expect(seen);
        }
    }
}

test "history can be rebound or cleared in preferences without taking another shortcut" {
    const types = @import("platform/platform.zig");
    const history = @backingInt(config.HotkeySlot.clipboard_history);
    var cfg = config.Config{};
    var temporary: config.TemporaryKeys = @splat(@splat(0));
    var ui = Prefs{ .recording_hk_slot = history, .temporary = &temporary };
    var changed = false;
    try expect(ui.on_key(&cfg, 'W', types.MOD_ALT, &changed));
    try expect(!changed and ui.hotkey_conflict);
    try equal("Alt+Shift+V", cfg.hotkey_slice(history));
    try expect(ui.on_key(&cfg, 'B', types.MOD_ALT, &changed));
    try expect(changed and ui.recording_hk_slot == -1);
    try equal("Alt+B", cfg.hotkey_slice(history));
    ui.recording_hk_slot = history;
    try expect(ui.on_key(&cfg, 8, 0, &changed) and changed);
    try equal("None", cfg.hotkey_slice(history));
}
