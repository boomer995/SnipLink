/*
 * win_record_ui.c
 *
 * The UI thread owns the editable frame, countdown and toolbar. The worker
 * keeps a fixed frame size and reads the new origin between frames.
 */

#include "win_media.h"
#include "win_labels.h"
#include <windowsx.h>

enum { EDGE_L = 1, EDGE_T = 2, EDGE_R = 4, EDGE_B = 8, MOVE_FRAME = 15 };
enum { TIMER_RECORD = 2, TIMER_PAN = 4, REC_WM_DONE = WM_APP + 22 };
enum { END_SAVE = 1, END_DISCARD };

typedef struct {
    HWND guide_hwnd, bar_hwnd, popup, pan;
    LONG64 origin;
    HANDLE stop, pause, changed, worker;
    RecParams params;
    RecOutput output;
    WCHAR destination[MAX_PATH];
    int folder_len;
    snip_record_bar_t bar;
    win_bar_drag_t drag;
    RECT monitor, work, selection, region, drag_rect, frame;
    POINT drag_point;
    LONG cursor, mute, complete, decision;
    int edges, frame_t, frame_style;
    bool dialog, border, panning, show_toolbar;
    UINT shortcuts;
    HRESULT result;
    bool published, automated, exact_path;
    HFONT font;
    win_label_t text;
    HBRUSH stripe;
    uint32_t *pixels;
    size_t capacity;
} win_rec_state_t;

static win_rec_state_t g_rec;
static bool pause_allowed;

static int px(int n) { return lroundf(n * g_rec.params.scale); }
static bool ready(void) { return !g_rec.bar.live && g_rec.bar.phase != SNIP_REC_COUNTDOWN; }
static bool started(void) { return g_rec.bar.live && g_rec.bar.phase != SNIP_REC_PREPARING; }
static void rec_action(int id);

/* A nested screenshot owns Enter and Esc until its last editor closes.
 * Restore the bindings for the current stage, even if recording started
 * or finished while the screenshot was active. */
void win_record_shortcuts(bool enable) {
    HWND bar = g_rec.bar_hwnd;
    if (!bar) return;
    enable = enable && !snip_core_is_capturing() && !win_long_active();
    if (g_rec.bar.live) enable = enable && pause_allowed && g_rec.bar.phase != SNIP_REC_FINALIZING && !g_rec.dialog;
    else if (win_prefs_active()) enable = false;
    if (!!g_rec.shortcuts == enable) return;
    if (!enable) {
        UnregisterHotKey(bar, SNIP_REC_START);
        UnregisterHotKey(bar, SNIP_REC_CANCEL);
        UnregisterHotKey(bar, SNIP_REC_PAUSE);
        g_rec.shortcuts = 0;
    } else if (g_rec.bar.live) {
        if (RegisterHotKey(bar, SNIP_REC_PAUSE, MOD_CONTROL | MOD_SHIFT | MOD_NOREPEAT, 'P'))
            g_rec.shortcuts = 1u << SNIP_REC_PAUSE;
    } else {
        if (RegisterHotKey(bar, SNIP_REC_START, MOD_NOREPEAT, VK_RETURN))
            g_rec.shortcuts |= 1u << SNIP_REC_START;
        if (RegisterHotKey(bar, SNIP_REC_CANCEL, MOD_NOREPEAT, VK_ESCAPE))
            g_rec.shortcuts |= 1u << SNIP_REC_CANCEL;
    }
}

/* Release the temporary binding before the daemon registers user keys. */
void win_record_sync_pause(bool allowed) {
    pause_allowed = allowed;
    if (g_rec.bar.live) win_record_shortcuts(allowed);
}

static void win_rec_cleanup(void) {
    if (g_rec.worker) CloseHandle(g_rec.worker);
    if (g_rec.params.begin) CloseHandle(g_rec.params.begin);
    if (g_rec.stop) CloseHandle(g_rec.stop);
    if (g_rec.pause) CloseHandle(g_rec.pause);
    if (g_rec.changed) CloseHandle(g_rec.changed);
    if (g_rec.pan) DestroyWindow(g_rec.pan);
    if (g_rec.popup) DestroyWindow(g_rec.popup);
    if (g_rec.guide_hwnd) DestroyWindow(g_rec.guide_hwnd);
    if (g_rec.bar_hwnd) {
        win_record_shortcuts(false);
        DestroyWindow(g_rec.bar_hwnd);
    }
    if (g_rec.font) DeleteObject(g_rec.font);
    if (g_rec.stripe) DeleteObject(g_rec.stripe);
    free(g_rec.pixels);
    g_rec = (win_rec_state_t){0};
}

static int fit(int pos, int low, int high, int size) {
    int margin = px(4);
    return CLAMPI(pos, low + margin, MAXI(low + margin, high - size - margin));
}

static RECT rec_bar_work(RECT *r) {
    MONITORINFO mi = { .cbSize = sizeof(mi) };
    return GetMonitorInfoW(MonitorFromRect(r, MONITOR_DEFAULTTONEAREST), &mi) ? mi.rcWork : g_rec.work;
}

static POINT bar_position(int w, int h) {
    RECT area = g_rec.region, work = g_rec.work;
    int gap = g_rec.frame_t + px(6);
    int x = area.right - w, y = area.bottom + gap;
    if (y + h > work.bottom) y = area.top - h - gap;
    if (y < work.top) {
        x = work.right - w - px(14);
        y = work.bottom - h - px(14);
    }
    RECT placed;
    if (g_rec.drag.placed && GetWindowRect(g_rec.bar_hwnd, &placed)) {
        work = rec_bar_work(&placed);
        x = placed.left;
        y = placed.top;
    }
    return (POINT){fit(x, work.left, work.right, w), fit(y, work.top, work.bottom, h)};
}

static bool stop_available;

static void rec_layout(void) {
    if (g_rec.bar.live && !g_rec.show_toolbar) {
        ShowWindow(g_rec.popup, SW_HIDE);
        ShowWindow(g_rec.bar_hwnd, SW_HIDE);
        return;
    }
    snip_size_t extent = snip_core_record_size(&g_rec.bar, g_rec.params.scale);
    int w = extent.width, h = extent.height;
    POINT p = bar_position(w, h);
    RECT last;
    bool resized = !GetClientRect(g_rec.bar_hwnd, &last) || last.right != w || last.bottom != h;
    UINT flags = SWP_NOACTIVATE | SWP_SHOWWINDOW;
    if (g_rec.edges && !resized) flags |= SWP_NOZORDER | SWP_NOSIZE;
    SetWindowPos(g_rec.bar_hwnd, HWND_TOPMOST, p.x, p.y, w, h, flags);
    InvalidateRect(g_rec.bar_hwnd, NULL, FALSE);
    if (resized) UpdateWindow(g_rec.bar_hwnd);
}

// A disabled or unregistered key must never leave a hidden recording without Stop.
void win_record_stop_available(bool available) {
    stop_available = available;
    if (!available && g_rec.bar.live && !g_rec.show_toolbar && g_rec.bar.phase != SNIP_REC_FINALIZING) {
        g_rec.show_toolbar = true;
        rec_layout();
    }
}

/* The ring is a window region. Tile a small diagonal stripe instead of
 * allocating and clearing a desktop-sized BGRA buffer for each drag. */
static HBRUSH stripe_brush(bool paused) {
    int period = 2 * MAXI(6, px(8));
    uint32_t *pixels;
    HBITMAP tile = win_bitmap(period, period, &pixels);
    if (!tile) return NULL;
    for (int y = 0; y < period; ++y) {
        for (int x = 0; x < period; ++x) {
            bool on = (x + y) % period < period / 2;
            *pixels++ = paused ? (on ? 0xF5A623 : 0x3A3A40) : (on ? 0x1A8CFF : 0xFFFFFF);
        }
    }
    HBRUSH brush = CreatePatternBrush(tile);
    DeleteObject(tile);
    return brush;
}

static int guide_style(void) {
    return snip_core_record_guide(&g_rec.bar, g_rec.border, g_rec.panning);
}

/* Only reserve extra space during a resize. Leave room in both directions
 * so a drag around a capacity boundary won't alternate between two sizes. */
static int guide_capacity(int length, int current) {
    if (!ready() || !g_rec.edges) return length;
    if (current >= length && current - length < 192) return current;
    return length + 96;
}

static void rec_frame(void) {
    HWND hwnd = g_rec.guide_hwnd;
    int style = guide_style();
    bool edit = style == SNIP_GUIDE_EDITABLE;
    int t = edit ? MAXI(5, px(6)) : MAXI(2, px(3));
    if (style == SNIP_GUIDE_HIDDEN) {
        g_rec.frame_style = style;
        ShowWindow(hwnd, SW_HIDE);
        return;
    }
    if (!edit && !(GetWindowLongPtrW(hwnd, GWL_EXSTYLE) & WS_EX_TRANSPARENT)) {
        SetWindowLongPtrW(hwnd, GWL_EXSTYLE, GetWindowLongPtrW(hwnd, GWL_EXSTYLE) | WS_EX_TRANSPARENT);
        if (g_rec.stripe) DeleteObject(g_rec.stripe);
        g_rec.stripe = NULL;
    }
    RECT r = g_rec.region, last = g_rec.frame;
    InflateRect(&r, t, t);
    int w = r.right - r.left, h = r.bottom - r.top;
    bool reshape = w != last.right - last.left || h != last.bottom - last.top || t != g_rec.frame_t;
    if (reshape) {
        HRGN ring = CreateRectRgn(0, 0, w, h);
        HRGN hole = CreateRectRgn(t, t, w - t, h - t);
        bool ok = ring && hole && CombineRgn(ring, ring, hole, RGN_DIFF) != ERROR && SetWindowRgn(hwnd, ring, FALSE);
        if (hole) DeleteObject(hole);
        if (!ok) {
            if (ring) DeleteObject(ring);
            g_rec.frame_style = SNIP_GUIDE_HIDDEN;
            ShowWindow(hwnd, SW_HIDE);
            return;
        }
    }
    /* The region, hit tests and stripe pattern use exact physical pixels.
     * Reuse the layered surface across small resizes instead of allocating
     * a monitor-sized surface on every mouse move. */
    RECT client = {0};
    GetClientRect(hwnd, &client);
    int width = guide_capacity(w, client.right);
    int height = guide_capacity(h, client.bottom);
    bool resize = width != client.right || height != client.bottom;
    bool show = g_rec.frame_style == SNIP_GUIDE_HIDDEN;
    g_rec.frame = r;
    g_rec.frame_t = t;
    if (resize || show || r.left != last.left || r.top != last.top) {
        UINT flags = SWP_NOACTIVATE | (show ? SWP_SHOWWINDOW : SWP_NOZORDER);
        flags |= resize ? SWP_NOCOPYBITS | SWP_NOREDRAW : SWP_NOSIZE;
        if (!SetWindowPos(hwnd, HWND_TOPMOST, r.left, r.top, width, height, flags)) {
            SetRectEmpty(&g_rec.frame);
            g_rec.frame_style = SNIP_GUIDE_HIDDEN;
            ShowWindow(hwnd, SW_HIDE);
            return;
        }
    }
    if (reshape || resize || style != g_rec.frame_style) {
        g_rec.frame_style = style;
        RedrawWindow(hwnd, NULL, NULL, RDW_INVALIDATE | RDW_NOERASE | RDW_UPDATENOW);
    }
}

void win_record_set_border(bool visible) {
    if (!g_rec.guide_hwnd || g_rec.border == visible) return;
    g_rec.border = visible;
    if (!ready() && g_rec.bar.phase != SNIP_REC_FINALIZING) rec_frame();
}

static POINT countdown_position(int side) {
    RECT r = g_rec.region;
    return (POINT){(r.left + r.right - side) / 2, (r.top + r.bottom - side) / 2};
}

static void rec_pan_layout(void) {
    RECT r = g_rec.region;
    SetWindowPos(g_rec.pan, g_rec.bar.phase == SNIP_REC_COUNTDOWN ? HWND_TOPMOST : g_rec.bar_hwnd, r.left, r.top,
        r.right - r.left, r.bottom - r.top, SWP_NOACTIVATE | SWP_SHOWWINDOW);
}

static int frame_edges(POINT p) {
    RECT r = g_rec.frame;
    int corner = g_rec.frame_t + px(18);
    int edges = p.x < r.left + corner ? EDGE_L : p.x >= r.right - corner ? EDGE_R : 0;
    edges |= p.y < r.top + corner ? EDGE_T : p.y >= r.bottom - corner ? EDGE_B : 0;
    int third = (r.right - r.left) / 3;
    return edges == EDGE_T && p.x >= r.left + third && p.x <= r.right - third ? MOVE_FRAME : edges;
}

/* Moving a selection changes no artwork. Keep all surfaces intact and
 * submit their origins together, including the interior drag target. */
static bool move_region(void) {
    RECT r = g_rec.region;
    UINT flags = SWP_NOACTIVATE | SWP_NOSIZE | SWP_NOZORDER | SWP_NOOWNERZORDER;
    HDWP batch = BeginDeferWindowPos(3);
    if (batch && g_rec.frame_style != SNIP_GUIDE_HIDDEN)
        batch = DeferWindowPos(batch, g_rec.guide_hwnd, NULL, r.left - g_rec.frame_t, r.top - g_rec.frame_t, 0, 0, flags);
    if (batch && IsWindowVisible(g_rec.pan))
        batch = DeferWindowPos(batch, g_rec.pan, NULL, r.left, r.top, 0, 0, flags);
    if (batch && g_rec.bar.phase == SNIP_REC_COUNTDOWN) {
        POINT pos = countdown_position(px(92));
        batch = DeferWindowPos(batch, g_rec.popup, NULL, pos.x, pos.y, 0, 0, flags);
    } else if (batch && !g_rec.drag.placed) {
        snip_size_t size = snip_core_record_size(&g_rec.bar, g_rec.params.scale);
        POINT pos = bar_position(size.width, size.height);
        batch = DeferWindowPos(batch, g_rec.bar_hwnd, NULL, pos.x, pos.y, 0, 0, flags);
    }
    if (!batch || !EndDeferWindowPos(batch)) return false;
    g_rec.frame = r;
    InflateRect(&g_rec.frame, g_rec.frame_t, g_rec.frame_t);
    return true;
}

/* Publish the aligned capture origin once. Only the window geometry
 * depends on whether this was a move, resize or toolbar action. */
static void rec_select(RECT rect, bool dragging) {
    snip_record_bar_t *b = &g_rec.bar;
    if (ready()) g_rec.params.format = b->format;
    RECT r = rec_format_region(rect, g_rec.params.format);
    g_rec.selection = rect;
    if (dragging && EqualRect(&r, &g_rec.region)) return;
    bool moved = dragging && b->width == r.right - r.left && b->height == r.bottom - r.top;
    g_rec.region = r;
    b->width = r.right - r.left;
    b->height = r.bottom - r.top;
    InterlockedExchange64(&g_rec.origin, (LONG64)(((ULONGLONG)(DWORD)r.top << 32) | (DWORD)r.left));
    if (moved && guide_style() == g_rec.frame_style && move_region()) return;

    rec_frame();
    if (b->phase != SNIP_REC_COUNTDOWN) rec_layout();
    else {
        int side = px(92);
        POINT p = countdown_position(side);
        SetWindowPos(g_rec.popup, HWND_TOPMOST, p.x, p.y, side, side, SWP_NOACTIVATE | SWP_SHOWWINDOW);
    }
    if (IsWindowVisible(g_rec.pan)) rec_pan_layout();
}

static void rec_drag(POINT p) {
    RECT r = g_rec.drag_rect, m = g_rec.monitor;
    int dx = p.x - g_rec.drag_point.x, dy = p.y - g_rec.drag_point.y, e = g_rec.edges;
    snip_rect_t next = snip_core_record_drag(&g_rec.bar,
        (snip_rect_t){r.left, r.top, r.right, r.bottom}, (snip_rect_t){m.left, m.top, m.right, m.bottom}, e, dx, dy);
    r = (RECT){next.left, next.top, next.right, next.bottom};
    if (!EqualRect(&r, &g_rec.selection)) rec_select(r, true);
}

static bool can_pan(void) {
    return g_rec.bar.phase != SNIP_REC_FINALIZING && !g_rec.dialog && !snip_core_is_capturing() && !win_long_active();
}

/* Drag by default before starting. During recording let input through
 * unless Alt is held. Keep an existing grab until release. */
static bool wants_pan(bool alt) {
    return (g_rec.bar.phase == SNIP_REC_IDLE) != alt;
}

static void rec_pan_tick(void) {
    POINT pt;
    bool allowed = can_pan();
    if (g_rec.panning) {
        if (allowed) {
            if (GetAsyncKeyState(VK_LBUTTON) < 0) {
                if (GetCursorPos(&pt)) rec_drag(pt);
                return;
            }
            // Drain a queued release before treating this as lost capture.
            MSG pending;
            if (PeekMessageW(&pending, g_rec.pan, WM_LBUTTONUP, WM_LBUTTONUP, PM_NOREMOVE)) return;
        }
        if (GetCapture() == g_rec.pan) ReleaseCapture();
        g_rec.panning = false;
        g_rec.edges = 0;
    }
    HWND pan = g_rec.pan;
    bool show = allowed && wants_pan(GetAsyncKeyState(VK_MENU) < 0) && !g_rec.edges && !g_rec.drag.active;
    bool visible = IsWindowVisible(pan);
    if (!show) {
        if (visible) ShowWindow(pan, SW_HIDE);
        return;
    }
    if (!visible) rec_pan_layout();
    // A stationary pointer may miss WM_SETCURSOR when the window under it changes.
    CURSORINFO ci = {sizeof ci};
    HCURSOR move = (HCURSOR)GetClassLongPtrW(pan, GCLP_HCURSOR);
    if (GetCursorInfo(&ci) && ci.flags == CURSOR_SHOWING && ci.hCursor != move &&
        WindowFromPoint(ci.ptScreenPos) == pan)
        SetCursor(move);
}

// Under encoder load the live cursor can be ahead of a queued press or release.
static POINT message_point(void) {
    DWORD pos = GetMessagePos();
    return (POINT){ GET_X_LPARAM(pos), GET_Y_LPARAM(pos) };
}

static LRESULT CALLBACK rec_guide_proc(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    POINT p;
    bool pan = hwnd == g_rec.pan;
    switch (msg) {
        case WM_TIMER:
            if (wp == TIMER_PAN) rec_pan_tick();
            return 0;
        case WM_SETCURSOR: {
            if (pan || !ready() || !GetCursorPos(&p)) break;
            int e = g_rec.edges ? g_rec.edges : frame_edges(p);
            LPCWSTR cursor = e == MOVE_FRAME ? IDC_SIZEALL :
                e == (EDGE_L | EDGE_T) || e == (EDGE_R | EDGE_B) ? IDC_SIZENWSE :
                e == (EDGE_R | EDGE_T) || e == (EDGE_L | EDGE_B) ? IDC_SIZENESW :
                e & (EDGE_L | EDGE_R) ? IDC_SIZEWE : IDC_SIZENS;
            SetCursor(LoadCursorW(NULL, cursor));
            return TRUE;
        }
        case WM_LBUTTONDOWN:
            if (pan ? can_pan() && wants_pan(GetKeyState(VK_MENU) < 0) : ready()) {
                g_rec.drag_point = message_point();
                g_rec.drag_rect = g_rec.selection;
                g_rec.panning = pan;
                g_rec.edges = pan ? MOVE_FRAME : frame_edges(g_rec.drag_point);
                SetCapture(hwnd);
            }
            return 0;
        case WM_MOUSEMOVE:
        case WM_LBUTTONUP:
            if (g_rec.edges && (pan ? g_rec.panning && can_pan() : ready())) {
                /* Follow the newest position while dragging, but commit the
                 * exact queued release even if the pointer has moved on. */
                if (msg == WM_LBUTTONUP || GetAsyncKeyState(VK_LBUTTON) >= 0 || !GetCursorPos(&p))
                    p = message_point();
                rec_drag(p);
            }
            if (msg == WM_LBUTTONUP && GetCapture() == hwnd) ReleaseCapture();
            return 0;
        case WM_CAPTURECHANGED:
            g_rec.edges = 0;
            g_rec.panning = false;
            if (pan && guide_style() == SNIP_GUIDE_HIDDEN) rec_frame();
            return 0;
        case WM_PAINT: {
            if (pan) break;
            PAINTSTRUCT ps;
            HDC dc = BeginPaint(hwnd, &ps);
            RECT r = g_rec.frame;
            OffsetRect(&r, -r.left, -r.top);
            int style = guide_style();
            bool striped = style == SNIP_GUIDE_EDITABLE || style == SNIP_GUIDE_PAUSED;
            if (striped && !g_rec.stripe) g_rec.stripe = stripe_brush(style == SNIP_GUIDE_PAUSED);
            SetDCBrushColor(dc, style == SNIP_GUIDE_RECORDING ? RGB(229,72,77) : RGB(26,140,255));
            FillRect(dc, &r, striped && g_rec.stripe ? g_rec.stripe : GetStockObject(DC_BRUSH));
            if (style == SNIP_GUIDE_EDITABLE) {
                int len = MINI(px(16), MINI(r.right, r.bottom) / 4);
                for (int i = 0; i < 4; ++i) {
                    int x = i & 1 ? r.right - len : 0, y = i & 2 ? r.bottom - len : 0;
                    RECT corner = {x, y, x + len, y + len};
                    FillRect(dc, &corner, GetStockObject(WHITE_BRUSH));
                }
            }
            EndPaint(hwnd, &ps);
            return 0;
        }
    }
    return DefWindowProcW(hwnd, msg, wp, lp);
}

static void popup_font(bool countdown) {
    if (g_rec.font) DeleteObject(g_rec.font);
    g_rec.font = CreateFontW(-px(countdown ? 46 : 12), 0, 0, 0, countdown ? FW_BOLD : FW_NORMAL,
        FALSE, FALSE, FALSE, DEFAULT_CHARSET, 0, 0, CLEARTYPE_QUALITY, 0, win_ui_face());
}

static LRESULT CALLBACK rec_popup_proc(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    if (msg == WM_LBUTTONUP && g_rec.bar.phase == SNIP_REC_COUNTDOWN) {
        rec_action(SNIP_REC_START);
        return 0;
    }
    if (msg == WM_PAINT) {
        PAINTSTRUCT ps;
        HDC dc = BeginPaint(hwnd, &ps);
        RECT r;
        GetClientRect(hwnd, &r);
        bool dark = snip_core_is_dark_theme();
        bool cd = g_rec.bar.phase == SNIP_REC_COUNTDOWN;
        SetDCBrushColor(dc, cd ? RGB(26,140,255) : dark ? 0x5A5A5A : 0x8C8C8C);
        FillRect(dc, &r, GetStockObject(DC_BRUSH));
        int t = cd ? MAXI(1, px(2)) : 1;
        InflateRect(&r, -t, -t);
        SetDCBrushColor(dc, dark ? 0x2B2B2B : cd ? 0xF7F7F7 : 0xFFFFFF);
        FillRect(dc, &r, GetStockObject(DC_BRUSH));
        HGDIOBJ old = SelectObject(dc, g_rec.font);
        SetBkMode(dc, TRANSPARENT);
        SetTextColor(dc, dark ? 0xF0F0F0 : 0x1F1F1F);
        WCHAR digit[] = {(WCHAR)(L'0' + CLAMPI(g_rec.bar.clock.remaining, 1, 9)), 0};
        DrawTextW(dc, cd ? digit : g_rec.text, -1, &r, DT_CENTER | DT_VCENTER | DT_SINGLELINE | DT_NOPREFIX);
        SelectObject(dc, old);
        EndPaint(hwnd, &ps);
        return 0;
    }
    return DefWindowProcW(hwnd, msg, wp, lp);
}

static void rec_tip(void) {
    if (!g_rec.popup || g_rec.bar.phase == SNIP_REC_COUNTDOWN) return;
    if (g_rec.bar.live && !g_rec.show_toolbar) {
        ShowWindow(g_rec.popup, SW_HIDE);
        return;
    }
    int center;
    UINT hover = g_rec.bar.hover;
    bool bound = hover <= SNIP_REC_STOP && (g_rec.shortcuts & (1u << hover));
    const char *text = snip_core_record_hint(&g_rec.bar, g_rec.params.scale, bound, &center);
    if (!text || !win_wide(text, g_rec.text, 160)) {
        ShowWindow(g_rec.popup, SW_HIDE);
        return;
    }
    RECT r;
    GetWindowRect(g_rec.bar_hwnd, &r);
    RECT work = rec_bar_work(&r);
    HDC dc = GetDC(g_rec.popup);
    HGDIOBJ old = SelectObject(dc, g_rec.font);
    SIZE size = {0};
    GetTextExtentPoint32W(dc, g_rec.text, lstrlenW(g_rec.text), &size);
    SelectObject(dc, old);
    ReleaseDC(g_rec.popup, dc);
    int w = size.cx + px(14), h = px(24);
    int x = fit(r.left + center - w / 2, work.left, work.right, w);
    int y = r.bottom + px(4);
    if (y + h > work.bottom - px(4)) y = r.top - h - px(4);
    SetWindowPos(g_rec.popup, HWND_TOPMOST, x, y, w, h, SWP_NOACTIVATE | SWP_SHOWWINDOW);
    InvalidateRect(g_rec.popup, NULL, FALSE);
}

static bool record_publish(void);
static bool record_size(uint64_t *bytes);

static DWORD WINAPI record_worker(void *unused) {
    (void)unused;
    HRESULT close_hr = S_OK;
    HRESULT hr = rec_session_run(&g_rec.params, g_rec.stop, g_rec.pause, g_rec.changed,
                                 0, g_rec.bar_hwnd, &g_rec.output, NULL, &close_hr);
    g_rec.result = hr == S_OK ? close_hr : hr;
    /* Losing the display can finish a clip without a stop request. A discard
     * already chosen in the UI must win before any file is published. */
    if (g_rec.result == S_OK && (g_rec.output.interrupted || WaitForSingleObject(g_rec.stop, 0) == WAIT_OBJECT_0) &&
        InterlockedCompareExchange(&g_rec.decision, END_SAVE, 0) != END_DISCARD) {
        if (g_rec.output.tag_hd_mp4) rec_tag_mp4(g_rec.params.path);
        // Publishing to another volume can block on a full file copy.
        uint64_t bytes;
        if (record_size(&bytes) && bytes) g_rec.published = record_publish();
    }
    // Publish the result before posting. The UI can release the session
    // as soon as it sees complete, even while this thread is returning.
    HWND bar = g_rec.bar_hwnd;
    InterlockedExchange(&g_rec.complete, 1);
    PostMessageW(bar, REC_WM_DONE, 0, 0);
    return 0;
}

static bool create_record_temp(const WCHAR *folder, int n, DWORD access) {
    RecParams *p = &g_rec.params;
    if (n <= 0 || n > MAX_PATH - 39) return false;
    memcpy(p->path, folder, n * sizeof(WCHAR));
    wsprintfW(p->path + n, L"sniplite-%08x-%08x.part.%S", GetCurrentProcessId(), GetTickCount(), snip_core_record_extension(&g_rec.bar));
    DWORD share = access & DELETE ? FILE_SHARE_READ | FILE_SHARE_WRITE | FILE_SHARE_DELETE : 0;
    HANDLE file = CreateFileW(p->path, access, share, NULL, CREATE_NEW, FILE_ATTRIBUTE_NORMAL, NULL);
    if (file == INVALID_HANDLE_VALUE) return false;
    if (share) {
        // A drop folder can grant DELETE on creation but deny it on reopen.
        // Verify the encoder and rename can reopen before writing any frames.
        HANDLE probe = CreateFileW(p->path, GENERIC_READ | GENERIC_WRITE | DELETE,
                                   share, NULL, OPEN_EXISTING, FILE_ATTRIBUTE_NORMAL, NULL);
        if (probe == INVALID_HANDLE_VALUE) {
            FILE_DISPOSITION_INFO info = { TRUE };
            SetFileInformationByHandle(file, FileDispositionInfo, &info, sizeof(info));
            CloseHandle(file);
            return false;
        }
        CloseHandle(probe);
    }
    CloseHandle(file);
    return true;
}

/* Keep the encoder on a local disk. When the output is on another fixed
 * drive, write beside it and finish with a rename instead of a full copy.
 * Missing, long, remote or unwritable folders retain the system temp path. */
static bool record_temp(void) {
    WCHAR folder[MAX_PATH];
    DWORD len = GetTempPathW(MAX_PATH, folder);
    const WCHAR *dst = g_rec.destination;
    if (g_rec.folder_len >= 3 && dst[1] == L':' && (dst[2] == L'\\' || dst[2] == L'/') &&
        (!len || len >= MAX_PATH || CompareStringOrdinal(dst, 2, folder, 2, TRUE) != CSTR_EQUAL)) {
        WCHAR root[] = { dst[0], L':', L'\\', 0 };
        if (GetDriveTypeW(root) == DRIVE_FIXED &&
            create_record_temp(dst, g_rec.folder_len, GENERIC_WRITE | DELETE)) return true;
    }
    return len < MAX_PATH && create_record_temp(folder, (int)len, GENERIC_WRITE);
}

static bool record_prepare(bool countdown) {
    RecParams *p = &g_rec.params;
    const snip_record_bar_t *b = &g_rec.bar;
    p->region = g_rec.region;
    p->origin = &g_rec.origin;
    p->options = (RecOptions){b->fps, snip_core_record_bitrate(b)};
    p->audio = b->audio;
    p->click_fx = b->clicks;
    p->cursor = &g_rec.cursor;
    p->mute = &g_rec.mute;
    g_rec.cursor = b->cursor;
    g_rec.stop = CreateEventW(NULL, TRUE, FALSE, NULL);
    g_rec.pause = CreateEventW(NULL, TRUE, FALSE, NULL);
    g_rec.changed = CreateEventW(NULL, FALSE, FALSE, NULL);
    if (countdown) p->begin = CreateEventW(NULL, TRUE, FALSE, NULL);
    if (g_rec.stop && g_rec.pause && g_rec.changed && (!countdown || p->begin))
        g_rec.worker = CreateThread(NULL, 0, record_worker, NULL, 0, NULL);
    if (g_rec.worker) return true;
    DeleteFileW(p->path);
    return false;
}

static bool record_begin(bool counted) {
    snip_record_bar_t *b = &g_rec.bar;
    if (!g_rec.worker && !record_temp()) return false;
    win_record_shortcuts(false);
    ShowWindow(g_rec.popup, SW_HIDE);
    if (counted) {
        SetTimer(g_rec.bar_hwnd, TIMER_RECORD, 100, NULL);
        popup_font(false);
        SetLayeredWindowAttributes(g_rec.popup, 0, 255, LWA_ALPHA);
    }
    if (!g_rec.automated) snip_core_record_remember(b);
    b->live = true;
    if (!stop_available) g_rec.show_toolbar = true;
    win_record_shortcuts(true);
    rec_frame();
    rec_layout();
    if (!g_rec.worker) return record_prepare(false);
    SetEvent(g_rec.params.begin);
    return true;
}

static void rec_finish(bool discard) {
    if (!g_rec.worker || g_rec.bar.phase == SNIP_REC_FINALIZING) return;
    InterlockedCompareExchange(&g_rec.decision, discard ? END_DISCARD : END_SAVE, 0);
    bool hide = discard || !started();
    snip_core_record_finish(&g_rec.bar);
    SetEvent(g_rec.stop);
    win_record_shortcuts(false);
    ShowWindow(g_rec.popup, SW_HIDE);
    ShowWindow(g_rec.guide_hwnd, SW_HIDE);
    if (hide) ShowWindow(g_rec.bar_hwnd, SW_HIDE);
    SetEvent(g_rec.changed);
    InvalidateRect(g_rec.bar_hwnd, NULL, FALSE);
}

static bool record_size(uint64_t *bytes) {
    WIN32_FILE_ATTRIBUTE_DATA attr;
    if (!GetFileAttributesExW(g_rec.params.path, GetFileExInfoStandard, &attr)) return false;
    *bytes = ((uint64_t)attr.nFileSizeHigh << 32) | attr.nFileSizeLow;
    return true;
}

/* Another screenshot can change the active app while the recorder is open.
 * Keep the original folder, title and timestamp, just as in 1.x. */
static void record_destination(void) {
    WCHAR stem[MAX_PATH];
    WCHAR *path = g_rec.destination;
    int n = win_capture_folder(path, snip_core_output_dir(true));
    if (n && win_capture_stem(stem) && n + lstrlenW(stem) + 12 < MAX_PATH) {
        g_rec.folder_len = n;
        lstrcpyW(path + n, stem);
    } else
        path[0] = 0;
}

/* Move only after the encoder closes. Never overwrite a file created while
 * recording or fall back to deleting a recording on a failed save. */
static bool record_publish(void) {
    WCHAR *path = g_rec.destination;
    int n = lstrlenW(path);
    if (!n) return false;
    if (g_rec.exact_path) return MoveFileExW(g_rec.params.path, path, MOVEFILE_COPY_ALLOWED | MOVEFILE_WRITE_THROUGH) != 0;
    char suffix[5];
    for (unsigned i = 0; snip_core_file_suffix(i, suffix); ++i) {
        wsprintfW(path + n, L"%S.%S", suffix, snip_core_record_extension(&g_rec.bar));
        if (MoveFileExW(g_rec.params.path, path, MOVEFILE_COPY_ALLOWED | MOVEFILE_WRITE_THROUGH)) return true;
        DWORD error = GetLastError();
        if (!win_name_taken(path, error)) break;
    }
    return false;
}

/* Report what the encoder actually received, including device loss after
 * the last toolbar update. The worker no longer touches the session. */
static void record_notice(const WCHAR *path, bool quitting) {
    const RecOutput *out = &g_rec.output;
    int missing = out->requested_audio & ~out->active_audio;
    bool warn = out->interrupted || missing || out->lost_audio;
    char buf[256];
    WCHAR title[256];
    win_wide(snip_core_record_notice(buf, out->interrupted, out->active_audio, missing, out->lost_audio), title, 256);
    // The toast timer no longer runs after the main message loop exits.
    if (!quitting) win_notice_recorded(title, path, &g_rec.work, warn);
    else if (warn) MessageBoxW(NULL, path, title, MB_ICONWARNING | MB_SETFOREGROUND | MB_TOPMOST);
}

/* The recording controls are hidden and the recorded app can still own
 * the foreground. Keep recovery paths visible until acknowledged. */
static void record_error(unsigned message, const WCHAR *path) {
    win_label_t text;
    const WCHAR *label = win_label(text, message);
    MessageBoxW(NULL, path ? path : label, path ? label : L"SnipLink",
                MB_SETFOREGROUND | MB_TOPMOST | (path ? MB_ICONWARNING : MB_ICONERROR));
}

static void record_save(bool quitting) {
    snip_core_record_finish(&g_rec.bar);
    g_rec.dialog = true;
    win_record_shortcuts(false);
    KillTimer(g_rec.bar_hwnd, TIMER_RECORD);
    ShowWindow(g_rec.popup, SW_HIDE);
    ShowWindow(g_rec.pan, SW_HIDE);
    ShowWindow(g_rec.guide_hwnd, SW_HIDE);
    ShowWindow(g_rec.bar_hwnd, SW_HIDE);
    const WCHAR *temp = g_rec.params.path;
    if (g_rec.published) {
        record_notice(g_rec.destination, quitting);
    } else if (g_rec.decision == END_DISCARD || g_rec.result == S_FALSE) {
        if (!DeleteFileW(temp)) {
            DWORD error = GetLastError();
            if (error != ERROR_FILE_NOT_FOUND && error != ERROR_PATH_NOT_FOUND)
                record_error(WL_COULD_NOT_DELETE_TEMPORARY_FILE, temp);
        }
    } else {
        uint64_t bytes;
        bool exists = record_size(&bytes);
        DWORD error = exists ? ERROR_SUCCESS : GetLastError();
        if ((exists && !bytes) || error == ERROR_FILE_NOT_FOUND || error == ERROR_PATH_NOT_FOUND) {
            if (exists) DeleteFileW(temp);
            record_error(WL_RECORDING_FAILED_CHECK_THE_ENCODER_OR_CHOOSE_ANOTHER_FORMAT, NULL);
        } else {
            unsigned msg = FAILED(g_rec.result) ? WL_RECORDING_FAILED_TEMPORARY_FILE_RETAINED : WL_SAVE_FAILED_TEMPORARY_FILE_RETAINED;
            record_error(msg, temp);
        }
    }
    win_rec_cleanup();
}

int win_record_state(void) {
    if (!g_rec.bar_hwnd) return 0;
    return g_rec.dialog ? SNIP_REC_BUSY : snip_core_record_status(&g_rec.bar);
}

void win_record_command(bool stop) {
    if (win_record_state() > 0) rec_action(stop ? SNIP_REC_STOP : SNIP_REC_PAUSE);
}

static void rec_pause(bool pause) {
    bool ok = pause ? SetEvent(g_rec.pause) : ResetEvent(g_rec.pause);
    if (!snip_core_record_ack(&g_rec.bar, ok, GetTickCount64())) return;
    SetEvent(g_rec.changed);
    if (g_rec.guide_hwnd) rec_frame();
    InvalidateRect(g_rec.bar_hwnd, NULL, FALSE);
    rec_tip();
}

void win_record_shutdown(void) {
    if (!g_rec.bar_hwnd || g_rec.dialog) return;
    if (g_rec.worker) {
        rec_finish(g_rec.bar.phase == SNIP_REC_COUNTDOWN);
        WaitForSingleObject(g_rec.worker, INFINITE);
        record_save(true);
    } else win_rec_cleanup();
}

static void rec_action(int id) {
    snip_record_bar_t *b = &g_rec.bar;
    if (g_rec.dialog) return;
    int effect = snip_core_record_action(b, id, GetTickCount64());
    switch (effect) {
        case SNIP_FX_IGNORE: return;
        case SNIP_FX_LAYOUT:
            rec_select(g_rec.selection, false);
            break;
        case SNIP_FX_CURSOR:
            InterlockedExchange(&g_rec.cursor, b->cursor);
            break;
        case SNIP_FX_MUTE:
            InterlockedExchange(&g_rec.mute, b->muted);
            SetEvent(g_rec.changed);
            break;
        case SNIP_FX_COUNTDOWN:
        case SNIP_FX_START:
        case SNIP_FX_START_COUNTED:
            if (g_rec.edges) ReleaseCapture();
            ShowWindow(g_rec.pan, SW_HIDE);
            if (effect != SNIP_FX_START_COUNTED && !SetTimer(g_rec.bar_hwnd, TIMER_RECORD,
                    effect == SNIP_FX_COUNTDOWN ? 1000 : 100, NULL)) {
                win_rec_cleanup();
                record_error(WL_RECORDING_FAILED_CHECK_THE_ENCODER_OR_CHOOSE_ANOTHER_FORMAT, NULL);
                return;
            }
            if (effect == SNIP_FX_COUNTDOWN) {
                ShowWindow(g_rec.bar_hwnd, SW_HIDE);
                popup_font(true);
                SetLayeredWindowAttributes(g_rec.popup, 0, 232, LWA_ALPHA);
                rec_select(g_rec.selection, false);
                InvalidateRect(g_rec.popup, NULL, FALSE);
                // H.264 driver setup can take most of a second on a cold start.
                if (g_rec.params.format != REC_FORMAT_MP4 || (record_temp() && record_prepare(true))) return;
            } else if (record_begin(effect == SNIP_FX_START_COUNTED)) return;
            win_rec_cleanup();
            record_error(WL_CANNOT_CREATE_RECORDING_FILE, NULL);
            return;
        case SNIP_FX_DISCARD:
            if (g_rec.worker) rec_finish(true);
            else win_rec_cleanup();
            return;
        case SNIP_FX_SAVE: rec_finish(false); return;
        case SNIP_FX_PAUSE_STREAM:
        case SNIP_FX_RESUME_STREAM: rec_pause(effect == SNIP_FX_PAUSE_STREAM); return;
    }
    InvalidateRect(g_rec.bar_hwnd, NULL, FALSE);
    rec_tip();
}

static void rec_tick(void) {
    snip_record_bar_t *b = &g_rec.bar;
    if (b->phase != SNIP_REC_COUNTDOWN && g_rec.worker && WaitForSingleObject(g_rec.worker, 0) == WAIT_OBJECT_0) {
        record_save(false);
        return;
    }
    int tick = snip_core_record_tick(b, GetTickCount64());
    if (tick == SNIP_TICK_BEGIN) rec_action(SNIP_REC_START);
    else if (b->phase == SNIP_REC_COUNTDOWN) {
        SetTimer(g_rec.bar_hwnd, TIMER_RECORD, b->clock.next_ms, NULL);
        if (tick == SNIP_TICK_REDRAW) InvalidateRect(g_rec.popup, NULL, FALSE);
    } else if (tick != SNIP_TICK_IDLE) {
        if (tick == SNIP_TICK_MEASURE) record_size(&b->file_bytes);
        InvalidateRect(g_rec.bar_hwnd, NULL, FALSE);
    }
}

static int rec_pointer(HWND hwnd, snip_pointer_kind_t kind, int hit) {
    snip_record_pointer_t result = snip_core_record_pointer(&g_rec.bar, kind, hit);
    if (result.hint) {
        if (g_rec.bar.hover) {
            TRACKMOUSEEVENT tracking = {sizeof(tracking), TME_LEAVE, hwnd, 0};
            TrackMouseEvent(&tracking);
        }
        rec_tip();
    }
    if (result.redraw) InvalidateRect(hwnd, NULL, FALSE);
    return result.action;
}

static LRESULT CALLBACK rec_bar_proc(HWND hwnd, UINT msg, WPARAM wp, LPARAM lp) {
    snip_record_bar_t *b = &g_rec.bar;
    if (win_bar_drag(hwnd, msg, wp, lp, &g_rec.drag)) {
        rec_pointer(hwnd, SNIP_POINTER_MOVE, 0);
        return TRUE;
    }
    switch (msg) {
        case WM_SETCURSOR: {
            POINT pt;
            if (LOWORD(lp) != HTCLIENT || !GetCursorPos(&pt) || !ScreenToClient(hwnd, &pt)) break;
            int id = snip_core_record_bar(b, g_rec.params.scale, pt.x, pt.y, NULL);
            SetCursor(LoadCursorW(NULL, id ? IDC_ARROW : IDC_SIZEALL));
            return TRUE;
        }
        case REC_WM_DONE:
            if (!g_rec.dialog && g_rec.worker && InterlockedCompareExchange(&g_rec.complete, 0, 0))
                record_save(false);
            return 0;
        case REC_WM_RECOVERY:
            if (snip_core_record_recovering(b, wp != 0)) {
                rec_pointer(hwnd, SNIP_POINTER_MOVE, 0);
                InvalidateRect(hwnd, NULL, FALSE);
            }
            return 0;
        case REC_WM_STARTED:
        case REC_WM_AUDIO_LOST:
            if (b->phase == SNIP_REC_FINALIZING || g_rec.dialog) return 0;
            if (msg == REC_WM_STARTED) {
                if (!snip_core_record_started(b, (ULONGLONG)lp)) return 0;
                if (g_rec.guide_hwnd) rec_frame();
                snip_core_record_audio(b, (int)wp, 0);
            } else if (!snip_core_record_audio(b, (int)lp, (int)wp)) return 0;
            rec_pointer(hwnd, SNIP_POINTER_MOVE, 0);
            rec_layout();
            return 0;
        case WM_TIMER:
            if (!g_rec.dialog && wp == TIMER_RECORD) rec_tick();
            return 0;
        case WM_HOTKEY:
            if (wp <= SNIP_REC_STOP && (g_rec.shortcuts & (1u << wp))) rec_action((int)wp);
            return 0;
        case WM_MOUSEMOVE:
        case WM_LBUTTONDOWN:
        case WM_LBUTTONUP: {
            int id = snip_core_record_bar(b, g_rec.params.scale, GET_X_LPARAM(lp), GET_Y_LPARAM(lp), NULL);
            if (msg == WM_LBUTTONDOWN) {
                rec_pointer(hwnd, SNIP_POINTER_DOWN, id);
                if (!id) win_bar_grab(hwnd, lp, &g_rec.drag);
                else if (b->pressed) SetCapture(hwnd);
            } else if (msg == WM_LBUTTONUP) {
                int action = rec_pointer(hwnd, SNIP_POINTER_UP, id);
                if (GetCapture() == hwnd) ReleaseCapture();
                if (action) rec_action(action);
            } else rec_pointer(hwnd, SNIP_POINTER_MOVE, id);
            return 0;
        }
        case WM_CAPTURECHANGED:
            if (b->pressed) rec_pointer(hwnd, SNIP_POINTER_UP, 0);
            return 0;
        case WM_MOUSELEAVE: rec_pointer(hwnd, SNIP_POINTER_MOVE, 0); return 0;
        case WM_CLOSE: rec_action(b->live ? SNIP_REC_STOP : SNIP_REC_CANCEL); return 0;
        case WM_PAINT: {
            PAINTSTRUCT ps;
            HDC dc = BeginPaint(hwnd, &ps);
            snip_size_t extent = snip_core_record_size(b, g_rec.params.scale);
            int w = extent.width, h = extent.height;
            size_t size = (size_t)w * h * 4;
            if (size > g_rec.capacity) {
                uint32_t *pixels = realloc(g_rec.pixels, size);
                if (pixels) {
                    g_rec.pixels = pixels;
                    g_rec.capacity = size;
                }
            }
            if (size && size <= g_rec.capacity) {
                snip_core_record_bar(b, g_rec.params.scale, 0, 0, g_rec.pixels);
                BITMAPINFO bi = {0};
                bi.bmiHeader = (BITMAPINFOHEADER){sizeof(BITMAPINFOHEADER), w, -h, 1, 32, BI_RGB};
                SetDIBitsToDevice(dc, 0, 0, w, h, 0, 0, 0, h, g_rec.pixels, &bi, DIB_RGB_COLORS);
            }
            EndPaint(hwnd, &ps);
            return 0;
        }
    }
    return DefWindowProcW(hwnd, msg, wp, lp);
}

static void present_record(win_context_t *win, RECT area, float scale, bool as_gif, bool automated) {
    if (area.right - area.left < 16 || area.bottom - area.top < 16) return;
    snip_settings_t prefs = snip_core_settings();
    MONITORINFO info = { .cbSize = sizeof(info) };
    if (!GetMonitorInfoW(MonitorFromRect(&area, MONITOR_DEFAULTTONEAREST), &info)) return;
    record_destination();
    g_rec.monitor = info.rcMonitor;
    g_rec.work = info.rcWork;
    g_rec.params.scale = scale;
    g_rec.border = prefs.rec_border;
    g_rec.show_toolbar = prefs.rec_toolbar;
    snip_core_record_init(&g_rec.bar, as_gif);
    if (automated) {
        g_rec.automated = true;
        g_rec.bar.countdown = 0;
        if (!as_gif && g_rec.bar.format == REC_FORMAT_GIF) g_rec.bar.fps = g_rec.bar.other_fps;
        g_rec.bar.format = as_gif ? REC_FORMAT_GIF : REC_FORMAT_MP4;
    }

    static bool registered;
    if (!registered) {
        WNDCLASSEXW wc = { .cbSize=sizeof(wc), .hInstance=win->instance,
            .hCursor=LoadCursorW(NULL, IDC_ARROW), .lpfnWndProc=rec_guide_proc,
            .lpszClassName=L"sniplite_next.rec_guide" };
        RegisterClassExW(&wc);
        wc.lpszClassName = L"sniplite_next.rec_pan";
        wc.hCursor = LoadCursorW(NULL, IDC_SIZEALL);
        wc.hbrBackground = GetStockObject(BLACK_BRUSH);
        RegisterClassExW(&wc);
        wc.hbrBackground = NULL;
        wc.hCursor = LoadCursorW(NULL, IDC_ARROW);
        wc.lpfnWndProc = rec_bar_proc;
        wc.lpszClassName = L"sniplite_next.rec_bar";
        RegisterClassExW(&wc);
        wc.lpfnWndProc = rec_popup_proc;
        wc.lpszClassName = L"sniplite_next.rec_popup";
        RegisterClassExW(&wc);
        registered = true;
    }
    DWORD ex = WS_EX_TOPMOST | WS_EX_TOOLWINDOW | WS_EX_NOACTIVATE;
    g_rec.guide_hwnd = CreateWindowExW(ex | WS_EX_LAYERED, L"sniplite_next.rec_guide", L"", WS_POPUP,
        0, 0, 1, 1, NULL, NULL, win->instance, NULL);
    g_rec.pan = CreateWindowExW(ex | WS_EX_LAYERED, L"sniplite_next.rec_pan", L"", WS_POPUP,
        0, 0, 1, 1, NULL, NULL, win->instance, NULL);
    g_rec.bar_hwnd = CreateWindowExW(ex, L"sniplite_next.rec_bar", L"", WS_POPUP,
        0, 0, 1, 1, NULL, NULL, win->instance, NULL);
    g_rec.popup = CreateWindowExW(ex | WS_EX_LAYERED, L"sniplite_next.rec_popup", L"", WS_POPUP,
        0, 0, 1, 1, NULL, NULL, win->instance, NULL);
    if (!g_rec.guide_hwnd || !g_rec.bar_hwnd || !g_rec.popup) {
        win_rec_cleanup();
        return;
    }
    popup_font(false);
    /* Unpainted pixels in a resized layered window start black. Black is
     * never part of a guide, so keep those pixels transparent. */
    SetLayeredWindowAttributes(g_rec.guide_hwnd, 0, 255, LWA_COLORKEY | LWA_ALPHA);
    SetLayeredWindowAttributes(g_rec.popup, 0, 255, LWA_ALPHA);
    // Leave the controls capturable only when explicitly requested.
    if (!prefs.rec_include_toolbar) {
        SetWindowDisplayAffinity(g_rec.bar_hwnd, WDA_EXCLUDEFROMCAPTURE);
        SetWindowDisplayAffinity(g_rec.popup, WDA_EXCLUDEFROMCAPTURE);
    }
    if (g_rec.pan && SetLayeredWindowAttributes(g_rec.pan, 0, 1, LWA_ALPHA))
        SetTimer(g_rec.pan, TIMER_PAN, 16, NULL);
    win_record_shortcuts(true);
    rec_select(area, false);
}

void win_record_start(void *ctx, int32_t display_index, snip_rect_t region, bool as_gif) {
    win_context_t *win = ctx;
    if (!win || g_rec.bar_hwnd || display_index < 0 || display_index >= win->captured_count) return;
    win_display_slot_t *slot = &win->slots[display_index];
    RECT area = {region.left, region.top, region.right, region.bottom};
    OffsetRect(&area, slot->monitor_rect.left, slot->monitor_rect.top);
    present_record(win, area, slot->scale_factor, as_gif, false);
}

/* A command supplies desktop pixels, never a slot left over from a previous capture. */
bool win_record_cli(win_context_t *win, const snip_rect_t *rect, bool gif, const WCHAR *path) {
    if (g_rec.bar_hwnd) return false;
    RECT area = {0};
    if (rect) area = (RECT){rect->left, rect->top, rect->right, rect->bottom};
    HMONITOR monitor = MonitorFromRect(&area, rect ? MONITOR_DEFAULTTONULL : MONITOR_DEFAULTTOPRIMARY);
    MONITORINFO info = {.cbSize = sizeof(info)};
    if (!monitor || !GetMonitorInfoW(monitor, &info)) return false;
    if (!rect) area = info.rcMonitor;
    RECT visible;
    if (!IntersectRect(&visible, &area, &info.rcMonitor) || !EqualRect(&area, &visible)) return false;
    if (*path && GetFileAttributesW(path) != INVALID_FILE_ATTRIBUTES) return false;
    present_record(win, area, win_monitor_scale(monitor), gif, true);
    if (!g_rec.bar_hwnd) return false;
    if (*path) {
        g_rec.exact_path = true;
        lstrcpyW(g_rec.destination, path);
        g_rec.folder_len = (int)(wcsrchr(path, L'\\') + 1 - path);
    }
    rec_action(SNIP_REC_START);
    return g_rec.bar_hwnd != NULL && g_rec.bar.live;
}
