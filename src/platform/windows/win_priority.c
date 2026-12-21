/*
 * win_priority.c
 *
 * Optional priority for the resident app's global shortcuts. Keep input
 * independent of the thread that waits for a desktop frame or a dialog.
 */

#include "win_platform.h"
#include <string.h>

static struct {
    HWND target;
    HANDLE thread, ready, stop;
    SRWLOCK lock;
    DWORD keys[SNIPLINK_HOTKEY_COUNT];
    bool installed, held[256];
    /* Owned exclusively by the input thread. */
    HHOOK hook;
    UINT_PTR timer;
    BYTE sides;
    bool settling;
} priority;

/* A remote viewer can consume Ctrl before Windows updates its async state.
 * Remember only left/right modifier bits. Never consume a modifier. */
static BYTE modifier_bit(DWORD key) {
    if (key >= VK_LSHIFT && key <= VK_RMENU) return (BYTE)(1u << (key - VK_LSHIFT));
    if (key == VK_LWIN || key == VK_RWIN) return (BYTE)(0x40u << (key - VK_LWIN));
    return 0;
}

static UINT modifiers(void) {
    UINT m = 0;
    if (priority.sides & 0x03) m |= MOD_SHIFT;
    if (priority.sides & 0x0c) m |= MOD_CONTROL;
    if (priority.sides & 0x30) m |= MOD_ALT;
    if (priority.sides & 0xc0) m |= MOD_WIN;
    if (GetAsyncKeyState(VK_CONTROL) & 0x8000) m |= MOD_CONTROL;
    if (GetAsyncKeyState(VK_MENU) & 0x8000) m |= MOD_ALT;
    if (GetAsyncKeyState(VK_SHIFT) & 0x8000) m |= MOD_SHIFT;
    if ((GetAsyncKeyState(VK_LWIN) | GetAsyncKeyState(VK_RWIN)) & 0x8000) m |= MOD_WIN;
    return m;
}

/* Only consume a matching press we queued, its repeats and its release.
 * Never call the core or wait for the application from this callback. */
static LRESULT CALLBACK shortcut(int code, WPARAM msg, LPARAM data) {
    if (code == HC_ACTION) {
        const KBDLLHOOKSTRUCT *event = (const KBDLLHOOKSTRUCT *)data;
        DWORD key = event->vkCode;
        if (key && key < ARRAYSIZE(priority.held)) {
            bool up = (event->flags & LLKHF_UP) != 0;
            BYTE side = modifier_bit(key);
            if (side) {
                if (up) priority.sides &= (BYTE)~side;
                else priority.sides |= side;
                return CallNextHookEx(NULL, code, msg, data);
            }
            if (priority.held[key]) {
                if (up) priority.held[key] = false;
                return 1;
            }
            if (!up && TryAcquireSRWLockShared(&priority.lock)) {
                DWORD binding = 0;
                int i = 0;
                for (; i < SNIPLINK_HOTKEY_COUNT; ++i) {
                    if (HIWORD(priority.keys[i]) != key) continue;
                    if (!binding) binding = MAKELONG(modifiers(), key);
                    if (priority.keys[i] == binding) break;
                }
                ReleaseSRWLockShared(&priority.lock);
                if (i < SNIPLINK_HOTKEY_COUNT && PostMessageW(priority.target, WM_HOTKEY, i + 1, binding)) {
                    priority.held[key] = true;
                    return 1;
                }
            }
        }
    }
    return CallNextHookEx(NULL, code, msg, data);
}

/* Some viewers install their own shortcut handler on activation. Renew
 * on focus and briefly during delayed activation, never on an idle loop.
 * Install first so a failed replacement leaves the previous handler alive. */
static void renew(void) {
    HHOOK next = SetWindowsHookExW(WH_KEYBOARD_LL, shortcut, GetModuleHandleW(NULL), 0);
    if (!next) return;
    if (priority.hook) UnhookWindowsHookEx(priority.hook);
    priority.hook = next;
}

static void CALLBACK activated(HWINEVENTHOOK hook, DWORD event, HWND hwnd, LONG object,
                               LONG child, DWORD thread, DWORD time) {
    (void)hook; (void)event; (void)object; (void)child; (void)thread; (void)time;
    if (!hwnd || hwnd != GetForegroundWindow()) return;
    priority.sides = 0;
    renew();
    if (priority.timer) KillTimer(NULL, priority.timer);
    priority.settling = true;
    priority.timer = SetTimer(NULL, 0, 100, NULL);
}

static DWORD WINAPI pump(void *unused) {
    (void)unused;
    MSG msg;
    priority.sides = 0;
    priority.timer = 0;
    renew();
    HWINEVENTHOOK focus = priority.hook ? SetWinEventHook(EVENT_SYSTEM_FOREGROUND,
        EVENT_SYSTEM_FOREGROUND, NULL, activated, 0, 0, WINEVENT_OUTOFCONTEXT | WINEVENT_SKIPOWNPROCESS) : NULL;
    priority.installed = priority.hook != NULL;
    SetEvent(priority.ready);
    while (priority.hook &&
           MsgWaitForMultipleObjects(1, &priority.stop, FALSE, INFINITE, QS_ALLINPUT) == WAIT_OBJECT_0 + 1) {
        while (PeekMessageW(&msg, NULL, 0, 0, PM_REMOVE)) {
            if (msg.message == WM_TIMER && msg.wParam == priority.timer) {
                KillTimer(NULL, priority.timer);
                priority.timer = priority.settling ? SetTimer(NULL, 0, 500, NULL) : 0;
                priority.settling = false;
                renew();
            } else DispatchMessageW(&msg);
        }
    }
    if (priority.timer) KillTimer(NULL, priority.timer);
    if (focus) UnhookWinEvent(focus);
    if (priority.hook) UnhookWindowsHookEx(priority.hook);
    priority.hook = NULL;
    return 0;
}

/* Called on the UI thread. Temporarily empty bindings during capture keep
 * the key-up paired without stopping and starting a thread on every F1. */
bool win_priority_sync(HWND target, const DWORD *keys) {
    if (!keys) {
        if (priority.thread) {
            SetEvent(priority.stop);
            WaitForSingleObject(priority.thread, INFINITE);
            CloseHandle(priority.stop);
            CloseHandle(priority.thread);
            priority.thread = NULL;
        }
        return false;
    }
    AcquireSRWLockExclusive(&priority.lock);
    memcpy(priority.keys, keys, sizeof(priority.keys));
    ReleaseSRWLockExclusive(&priority.lock);
    if (priority.thread) return true;
    bool any = false;
    for (int i = 0; i < SNIPLINK_HOTKEY_COUNT; ++i) any |= keys[i] != 0;
    if (!any) return false;
    memset(priority.held, 0, sizeof(priority.held));
    priority.target = target;
    priority.ready = CreateEventW(NULL, FALSE, FALSE, NULL);
    if (!priority.ready) return false;
    priority.stop = CreateEventW(NULL, FALSE, FALSE, NULL);
    if (priority.stop) priority.thread = CreateThread(NULL, 0, pump, NULL, 0, NULL);
    if (priority.thread) {
        WaitForSingleObject(priority.ready, INFINITE);
        if (!priority.installed) {
            CloseHandle(priority.thread);
            priority.thread = NULL;
        }
    }
    if (!priority.thread && priority.stop) CloseHandle(priority.stop);
    CloseHandle(priority.ready);
    return priority.thread != NULL;
}
