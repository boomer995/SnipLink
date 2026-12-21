/*
 * win_cli.c
 *
 * A finite command set shared by the first launch and subsequent clients.
 * The console and the resident process have independent lifetimes. Each client
 * owns its reply window, including while the user edits a selection.
 */

#include "win_cli.h"
#include "win_labels.h"
#include <shellapi.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define CLI_TAG 0x32434c53u
enum { START = SNIP_CMD_START, STATUS = SNIP_CMD_STATUS, QUIT = SNIP_CMD_QUIT, SETTINGS = SNIP_CMD_SETTINGS,
       CAPTURE = SNIP_CMD_CAPTURE, PIN = SNIP_CMD_PIN, PICK = SNIP_CMD_PICK, OCR = SNIP_CMD_OCR, COPY_OCR = SNIP_CMD_COPY_OCR };
enum { FULL = SNIP_ARG_FULL, REGION = SNIP_ARG_REGION, CLIP = SNIP_ARG_CLIP, AS_PIN = SNIP_ARG_PIN,
       ONCE = SNIP_ARG_ONCE, WAIT = SNIP_ARG_WAIT, JSON = 64, FORCE_GDI = SNIP_ARG_GDI, FORCE_DXGI = SNIP_ARG_DXGI,
       FOLDER = 512, BACKEND = FORCE_GDI | FORCE_DXGI };
enum { OK, FAILED_REQUEST, BAD_ARGUMENT, NOT_RUNNING, EMPTY, KEY_BUSY, CANCELED, PENDING };

typedef struct {
    DWORD verb, flags, page;
    WCHAR agent[80]; /* Keep one IPC layout across editions. */
    union {
        struct { snip_rect_t rect; wchar_t path[MAX_PATH]; };
        char keys[SNIP_HOTKEY_COUNT][32];
        snip_draw_t draw;
    };
} request_t;

static request_t client;
static struct {
    request_t request;
    HWND caller;
} pending;
static bool serving;
static HWND daemon;
static int result = PENDING;
enum { SHORT_REPLY = 2048 };
static char reply[SNIP_HAS_OCR ? 65536 : SHORT_REPLY];
static const char names[][12] = {
    "capture","copy","quick","pin","toggle_pins","picker","record","ocr","ocr_copy","long","window","size","restore","history"
};
_Static_assert(ARRAYSIZE(names) >= SNIPLINK_HOTKEY_COUNT, "hotkey names");

static void print_line(const char *text, bool error) {
    DWORD stream = error ? STD_ERROR_HANDLE : STD_OUTPUT_HANDLE;
    HANDLE h = GetStdHandle(stream);
    if ((!h || h == INVALID_HANDLE_VALUE) && AttachConsole(ATTACH_PARENT_PROCESS))
        h = GetStdHandle(stream);
    if (!h || h == INVALID_HANDLE_VALUE) return;
    DWORD mode, written;
    if (GetConsoleMode(h, &mode)) {
        wchar_t wide[sizeof(reply)];
        int n = win_wide(text, wide, ARRAYSIZE(wide));
        if (n) WriteConsoleW(h, wide, n-1, &written, NULL);
    } else WriteFile(h, text, (DWORD)strlen(text), &written, NULL);
}

static const char *version_number(void) {
    const char *version = snip_core_version();
    const char *space = strchr(version, ' ');
    return space ? space + 1 : version;
}

static const char *json_bool(bool b) { return b ? "true" : "false"; }

static int report(int rc) {
    bool json = client.flags & JSON;
    const char *s = reply;
    if (!*s) {
        if (rc == NOT_RUNNING) s = json ? "{\"running\":false}\n" : "not running\n";
        else if (json) s = rc == OK ? "{\"ok\":true}\n" : "{\"ok\":false}\n";
        else if (rc) {
            print_line(snip_core_win_label(win_system_language(), rc == BAD_ARGUMENT ?
                       WL_INVALID_ARGUMENTS_RUN_SNIPLITE_HELP : WL_COMMAND_FAILED), true);
            s = "\n";
        }
    }
    if (*s) print_line(s, rc && !json);
    return rc;
}

static bool eq(const wchar_t *a, const wchar_t *b) {
    return !lstrcmpiW(a, b);
}

static bool valid_rect(snip_rect_t r) {
    return r.left >= -1000000 && r.top >= -1000000 && r.right <= 1000000 && r.bottom <= 1000000 &&
           r.left < r.right && r.top < r.bottom;
}

static bool local_image(const wchar_t *path, bool folder) {
    if (!path[0]) return true;
    if (path[MAX_PATH-1] || !((path[0] >= L'A' && path[0] <= L'Z') ||
        (path[0] >= L'a' && path[0] <= L'z')) || path[1] != L':' || path[2] != L'\\' ||
        wcschr(path+2, L':')) return false;
    wchar_t root[] = {path[0], L':', L'\\', 0};
    if (GetDriveTypeW(root) == DRIVE_REMOTE) return false;
    if (folder) return true;
    const wchar_t *ext = wcsrchr(path, L'.');
    return ext && (eq(ext,L".png") || eq(ext,L".jpg") || eq(ext,L".jpeg") || eq(ext,L".bmp"));
}

#if SNIP_HAS_RECORD
bool win_record_cli(win_context_t *, const snip_rect_t *, bool, const WCHAR *);
static bool movie_path(const WCHAR *path, bool gif) {
    if (!*path) return true;
    if (!local_image(path,true)) return false;
    const WCHAR *ext = wcsrchr(path, L'.');
    return ext && eq(ext, gif ? L".gif" : L".mp4");
}
#endif

static bool resolve_image(const wchar_t *arg) {
    DWORD n = GetFullPathNameW(arg, MAX_PATH, client.path, NULL);
    if (!n || n >= MAX_PATH || !local_image(client.path, true)) return false;
#if SNIP_HAS_RECORD
    if (client.verb == SNIP_CMD_RECORD) return movie_path(client.path, client.flags & SNIP_ARG_GIF);
#endif
    if (client.verb == CAPTURE) {
        DWORD a = GetFileAttributesW(client.path);
        if (client.path[n-1] == L'\\' || (a != INVALID_FILE_ATTRIBUTES && (a & FILE_ATTRIBUTE_DIRECTORY))) {
            client.flags |= FOLDER;
            return true;
        }
    }
    return local_image(client.path, false);
}

static int parse(int argc, wchar_t **av) {
    if (argc < 2) { client.verb = START; return -1; }
    const wchar_t *cmd = av[1];
    if (eq(cmd, L"version") || eq(cmd,L"--version")) {
        if (argc == 3 && eq(av[2],L"--json")) {
            _snprintf(reply,sizeof(reply),"{\"version\":\"%s\"}\n",version_number());
            print_line(reply, false);
        } else {
            print_line(snip_core_version(), false);
            print_line("\n", false);
        }
        return OK;
    }
    if (eq(cmd,L"help") || eq(cmd,L"--help") || eq(cmd,L"-h") || eq(cmd,L"/?") ||
        (argc == 3 && (eq(av[2],L"--help") || eq(av[2],L"-h")))) {
        print_line(snip_core_cli_help(), false);
        return OK;
    }
    snip_command_t input;
    if (!snip_core_parse_command(argc, (const wchar_t *const *)av, &input)) return BAD_ARGUMENT;
#if SNIP_HAS_UPDATE
    if (input.verb == SNIP_CMD_UPDATE) {
        bool install = input.install, done = false;
        char tag[24] = {0};
        DWORD status = win_update_cli(install, tag, &done);
        const char *state = !status ? "portable" : status == SNIP_UPDATE_AVAILABLE ? "newer" :
                            status == SNIP_UPDATE_LATEST ? "latest" : "error";
        if (client.flags & JSON) {
            const char *result = !install ? "" : done ? ",\"installed\":true" : ",\"installed\":false";
            if (!status) _snprintf(reply,sizeof(reply),"{\"state\":\"portable\"%s}\n",result);
            else _snprintf(reply,sizeof(reply),"{\"state\":\"%s\",\"current\":\"%s\",\"latest\":\"%s\"%s}\n",
                           state,version_number(),tag,result);
        } else _snprintf(reply,sizeof(reply),"%s %s\n",done ? "installed" : state,tag);
        if (!status && install) return BAD_ARGUMENT;
        if (status && status != SNIP_UPDATE_LATEST && status != SNIP_UPDATE_AVAILABLE) return FAILED_REQUEST;
        print_line(reply, false);
        return OK;
    }
#endif
    client.verb = input.verb;
    client.flags |= input.flags;
    client.page = input.page;
    if (input.verb == SNIP_CMD_START) {
        for (int k = 0; k < SNIP_HOTKEY_COUNT; ++k)
            if (input.keys[k] && !win_utf8(av[input.keys[k]], client.keys[k], sizeof(client.keys[k]))) return BAD_ARGUMENT;
    } else if (input.verb == SNIP_CMD_DRAW) {
        client.draw = input.draw;
        if (input.path && !win_utf8(av[input.path],client.draw.text,sizeof(client.draw.text))) return BAD_ARGUMENT;
    } else {
        client.rect = input.rect;
        if (input.path && !resolve_image(av[input.path])) return BAD_ARGUMENT;
    }
    return -1;
}

/* The caller pumps only sent messages. Copy the reply before returning
 * to the application, so a slow terminal never stalls the editor. */
static LRESULT CALLBACK receive(HWND hwnd, UINT msg, WPARAM sender, LPARAM lparam) {
    if (msg != WM_COPYDATA) return DefWindowProcW(hwnd,msg,sender,lparam);
    const COPYDATASTRUCT *data = (const COPYDATASTRUCT *)lparam;
    if ((HWND)sender != daemon || !data || data->dwData > CANCELED ||
        !data->lpData || data->cbData >= sizeof(reply)) return 0;
    memcpy(reply,data->lpData,data->cbData);
    reply[data->cbData] = 0;
    result = (int)data->dwData;
    return 1;
}

static int send_reply(HWND caller, int code, const char *text) {
    if (caller) {
        COPYDATASTRUCT data = { (ULONG_PTR)code, (DWORD)strlen(text), (void *)text };
        DWORD_PTR ack;
        if (!SendMessageTimeoutW(caller, WM_COPYDATA, (WPARAM)daemon, (LPARAM)&data,
                                 SMTO_BLOCK | SMTO_ABORTIFHUNG, 1500, &ack) || !ack)
            return FAILED_REQUEST;
    }
    return code;
}

/* A second start may arrive while the first is still creating windows. */
HWND win_cli_find(bool wait) {
    for (int i = 0;; ++i) {
        HWND hwnd = FindWindowExW(HWND_MESSAGE, NULL, SNIP_DAEMON_CLASS, NULL);
        if (hwnd || !wait || i >= 100) return hwnd;
        Sleep(10);
    }
}

static int forward(void) {
    daemon = win_cli_find(false);
    if (!daemon) {
        if (client.verb == STATUS || client.verb == QUIT) return NOT_RUNNING;
        wchar_t path[MAX_PATH], cmd[36];
        const wchar_t *mode = client.flags & ONCE ? L"--transient" : client.flags & FORCE_GDI ? L"--serve-gdi" :
                              client.flags & FORCE_DXGI ? L"--serve-dxgi" : L"--login";
        wsprintfW(cmd, L"sniplite %s", mode);
        DWORD n = GetModuleFileNameW(NULL, path, MAX_PATH);
        STARTUPINFOW si = { .cb = sizeof(si) };
        PROCESS_INFORMATION pi;
        if (!n || n >= MAX_PATH || !CreateProcessW(path, cmd, NULL, NULL, FALSE, 0, NULL, NULL, &si, &pi))
            return FAILED_REQUEST;
        CloseHandle(pi.hThread);
        WaitForInputIdle(pi.hProcess, 5000);
        CloseHandle(pi.hProcess);
        daemon = win_cli_find(true);
        if (!daemon) return FAILED_REQUEST;
    }
    DWORD pid;
    if (!GetWindowThreadProcessId(daemon, &pid)) return FAILED_REQUEST;
    WNDCLASSW wc = { .lpfnWndProc=receive, .lpszClassName=L"SnipLink.reply",
                     .hInstance=GetModuleHandleW(NULL) };
    static HWND window;
    if (!window && !RegisterClassW(&wc)) return FAILED_REQUEST;
    if (!window) window = CreateWindowExW(0,wc.lpszClassName,NULL,0,0,0,0,0,HWND_MESSAGE,NULL,wc.hInstance,NULL);
    if (!window) return FAILED_REQUEST;
    AllowSetForegroundWindow(pid);
    COPYDATASTRUCT data = { CLI_TAG, sizeof(client), &client };
    DWORD_PTR ack;
    if (!SendMessageTimeoutW(daemon,WM_COPYDATA,(WPARAM)window,(LPARAM)&data,
                             SMTO_ABORTIFHUNG,15000,&ack) || !ack) return FAILED_REQUEST;
    if (ack != PENDING + 1) return (int)ack-1;

    /* A pending capture may outlive the daemon. Never leave a shell waiting
     * when the application closes without a result. */
    HANDLE process = OpenProcess(SYNCHRONIZE,FALSE,pid);
    while (process && result == PENDING) {
        MSG msg;
        PeekMessageW(&msg,NULL,0,0,PM_NOREMOVE);
        if (result != PENDING || MsgWaitForMultipleObjects(1,&process,FALSE,INFINITE,QS_SENDMESSAGE) != WAIT_OBJECT_0+1) break;
    }
    if (process) CloseHandle(process);
    return result == PENDING ? FAILED_REQUEST : result;
}

static bool launch_mode(win_context_t *win, const wchar_t *arg, bool *once) {
    if (eq(arg, L"--once")) *once = true;
    else if (eq(arg, L"--transient")) serving = win->transient = true;
    else if (eq(arg, L"--serve-gdi")) client.flags |= FORCE_GDI;
    else if (eq(arg, L"--serve-dxgi")) client.flags |= FORCE_DXGI;
    else return eq(arg, L"--login");
    return true;
}

/* Parse launch modes and client requests alike. ShellExecute may quote a
 * single switch or append whitespace. Only a launch continues into WinMain. */
bool win_cli_dispatch(win_context_t *win, bool *once, int *status) {
    int n;
    wchar_t **av = CommandLineToArgvW(GetCommandLineW(), &n);
    if (!av) {
        *status = FAILED_REQUEST;
        return false;
    }
    if (n == 2 && launch_mode(win, av[1], once)) {
        LocalFree(av);
        return true;
    }
    for (int i=1; i<n; ++i)
        if (eq(av[i],L"--json")) client.flags |= JSON;
    int shim = n > 1 && eq(av[1], L"--cli");
#if SNIP_HAS_MCP
    if (n-shim >= 2 && eq(av[shim+1],L"mcp")) {
        extern int win_mcp_main(int, wchar_t **);
        *status = win_mcp_main(n-shim, av+shim);
        LocalFree(av);
        return false;
    }
#endif
    int rc = parse(n-shim, av+shim);
    LocalFree(av);
    *status = rc == OK ? OK : report(rc < 0 ? forward() : rc);
    return false;
}

static int status(win_context_t *win, const request_t *req, HWND caller) {
    bool released;
    unsigned failed = win_cli_hotkeys(req->verb == START, &released);
    bool json = req->flags & JSON;
    const char *version = snip_core_version();
    const char *backend = win_capture_backend();
    char buf[SHORT_REPLY];
    int n = json ?
        _snprintf(buf,sizeof(buf),"{\"running\":true,\"version\":\"%s\",\"pid\":%lu,\"backend\":\"%s\",\"capturing\":%s,\"pins\":%d,",
                  version_number(), GetCurrentProcessId(), backend, json_bool(snip_core_is_capturing() || win_long_active()), win->pin_count) :
        _snprintf(buf,sizeof(buf),"%s  PID %lu  %s  pins %d\n", version, GetCurrentProcessId(), backend, win->pin_count);
    if (json && n > 0) {
#if SNIP_HAS_RECORD
        n += _snprintf(buf+n, sizeof(buf)-n, "\"recording\":%d,", win_record_state());
#endif
        n += _snprintf(buf+n, sizeof(buf)-n, "\"hotkeys\":{");
    }
    for (unsigned i = 0; i < SNIPLINK_HOTKEY_COUNT; ++i) {
        const char *name = names[i];
        char key[32];
        if (win->transient) key[0] = 0;
        else snip_core_hotkey_label(i,key);
        bool ok = !(failed & (1u<<i));
        if (n<0 || n+100 >= (int)sizeof(buf)) return FAILED_REQUEST;
        n += json ? _snprintf(buf+n,100,"%s\"%s\":{\"key\":\"%s\",\"ok\":%s}",i?",":"",name,*key?key:"none",json_bool(ok))
                  : _snprintf(buf+n,100,"%s  %s%s\n",name,*key?key:"none",ok?"":" !");
    }
    if (json) {
        char time[192] = "null";
        if (win->last.focused) {
            _snprintf(time,sizeof(time),"{\"total_ms\":%.2f,\"grab_ms\":%.2f,\"windows_ms\":%.2f,\"paint_ms\":%.2f,\"focus_ms\":%.2f}",
                      win->last.focused - win->last.start, win->last.grab - win->last.start, win->last.ready - win->last.grab,
                      win->last.painted - win->last.ready, win->last.focused - win->last.painted);
        }
        _snprintf(buf+n,sizeof(buf)-n,"},\"hotkeys_released\":%s,\"last_capture\":%s}\n",json_bool(released),time);
    }
    return send_reply(caller, failed && req->verb == START ? KEY_BUSY : OK, buf);
}

static bool captured(void *ctx, int32_t index, snip_rect_t box, const uint32_t *pixels,
                     const uint8_t *png, size_t length, uint32_t action, bool scrolling) {
    win_context_t *win = ctx;
    request_t *r = &pending.request;
    int w = box.right-box.left, h = box.bottom-box.top;
    int x = box.left, y = box.top;
    if (index >= 0 && index < SNIP_MAX_DISPLAYS) {
        x += win->slots[index].monitor_rect.left;
        y += win->slots[index].monitor_rect.top;
    }
    double grab = win->first.grab - win->first.start;
    bool saved = action == SNIP_CAPTURE_SAVE, copied = action == SNIP_CAPTURE_TEXT || (!pixels && scrolling && action == SNIP_CAPTURE_COPY);
    bool pinned = action == SNIP_CAPTURE_PIN, ok = action != SNIP_CAPTURE_CANCEL && action != SNIP_CAPTURE_FAILURE;
    if (pixels) {
        if (*r->path) {
            if (r->flags & FOLDER) {
                wchar_t name[MAX_PATH];
                lstrcpyW(name, r->path);
                saved = win_save_in(name,pixels,w,h,png,length);
                if (saved) lstrcpyW(r->path, name);
            } else saved = win_save_named(r->path,pixels,w,h,w,png,length,false);
            ok = saved;
        }
        if (r->flags & CLIP) {
            copied = png ? win_hdr_output(win,png,length,2,pixels,w,h) : win_clipboard_write_image(win,pixels,w,h,w);
            ok = copied && ok;
        }
        if (r->flags & AS_PIN) {
            snip_rect_t frame = box;
            if (scrolling) frame.bottom = frame.top; // Fit the full strip inside the work area.
            pinned = win_pin_create(win,index,frame,pixels,w,h,w);
            ok = pinned && ok;
        }
    }
    // Never discard an edited selection if every destination failed.
    if (pixels && !(r->flags & (REGION|FULL)) && !saved && !copied && !pinned) {
        win_label_t text;
        win_notice(win_label(text, *r->path ? WL_SAVE_FAILED : WL_COPY_FAILED), 1400);
        return false;
    }
    win->capture_path = NULL;
    int rc = action == SNIP_CAPTURE_CANCEL ? CANCELED : ok ? OK : FAILED_REQUEST;
    HWND caller = pending.caller;
    if (caller) {
        char buf[SHORT_REPLY];
        if (r->flags & JSON) {
            static const char actions[][7] = { "cancel","copy","pin","save","text","ocr","error" };
            char detail[48], file[4*MAX_PATH] = "null";
            if (r->flags & (FULL|REGION)) _snprintf(detail,sizeof(detail),"\"grab_ms\":%.2f",grab);
            else _snprintf(detail,sizeof(detail),"\"action\":\"%s\"",scrolling ? "long" : actions[action]);
            if (*r->path && (pixels || saved)) {
                char path[3*MAX_PATH];
                if (win_utf8(r->path, path, sizeof(path))) {
                    char *p = file;
                    *p++ = '"';
                    for (const char *s=path;*s;s++) {
                        if (*s=='\\' || *s=='"') *p++ = '\\';
                        *p++ = (unsigned char)*s < 32 ? '?' : *s;
                    }
                    *p++ = '"';
                    *p = 0;
                }
            }
            _snprintf(buf,sizeof(buf),"{\"ok\":%s,%s,\"x\":%d,\"y\":%d,\"width\":%d,\"height\":%d,\"file\":%s,\"saved\":%s,\"clipboard\":%s,\"pinned\":%s}\n",
                     json_bool(ok), detail,x,y,w,h,file,json_bool(saved),json_bool(copied),json_bool(pinned));
        } else {
            _snprintf(buf,sizeof(buf),"%d x %d  %s\n",w,h,ok?"OK":"-");
        }
        send_reply(caller,rc,buf);
    }
    result = rc;
    memset(&pending, 0, sizeof(pending));
    return true;
}

/* A start override lasts for this process, until the user changes capture
 * mode. Apply it before the first GPU warm-up without modifying the INI. */
void win_cli_capture_mode(bool fast) {
    static bool initialized, previous;
    if (initialized && previous != fast) client.flags &= ~BACKEND;
    previous = fast;
    initialized = true;
    win_capture_set_fast(client.flags & BACKEND ? (client.flags & FORCE_DXGI) != 0 : fast);
}

static bool export_image(void *ctx, int32_t index, snip_rect_t box, const uint32_t *px,
                         const uint8_t *png, size_t length, uint32_t action, bool scrolling) {
    (void)index;
    (void)action;
    (void)scrolling;
    return win_save_named(ctx,px,box.right,box.bottom,box.right,png,length,false);
}

#if SNIP_HAS_OCR
/* The OCR backend admits only one job. Never hold up the message loop while
 * waiting for recognition, and never route a result to the active clipboard
 * unless that destination was requested explicitly. */
static struct {
    HWND caller;
    win_context_t *win;
    bool json, copy, queued;
#if SNIP_HAS_MCP
    WCHAR agent[80];
#endif
} text_job;

static void text_ready(const char *text, size_t len, bool ok, void *unused) {
    (void)unused;
    char *buf = malloc(sizeof(reply));
    char *dst = buf;
    if (ok && buf) {
        if (text_job.json) {
            strcpy(dst, "{\"ok\":true,\"text\":\"");
            dst += strlen(dst);
        }
        for (size_t i = 0; i < len; ++i) {
            if ((size_t)(dst - buf) > sizeof(reply)-12) { ok = false; break; }
            unsigned char c = (unsigned char)text[i];
            if (text_job.json && c < 32) {
                _snprintf(dst,7,"\\u%04x",(unsigned)c);
                dst += 6;
            } else {
                if (text_job.json && (c == '\\' || c == '"')) *dst++ = '\\';
                *dst++ = c;
            }
        }
        strcpy(dst, text_job.json ? "\"}\n" : "\n");
    } else ok = false;
    if (ok && text_job.copy) ok = win_clipboard_write_text(text_job.win,text,len);
    send_reply(text_job.caller,ok ? OK : FAILED_REQUEST,ok ? buf : text_job.json ?
        "{\"ok\":false,\"error\":\"OCR failed, empty or too long\"}\n" : "OCR failed, empty or too long\n");
#if SNIP_HAS_MCP
    if (*text_job.agent) win_mcp_notice(*text_job.agent == 1 ? L"" : text_job.agent);
#endif
    free(buf);
    memset(&text_job,0,sizeof(text_job));
}

static bool recognize_pixels(void *ctx, int32_t display, snip_rect_t box, const uint32_t *px,
                            const uint8_t *png, size_t length, uint32_t action, bool scrolling) {
    (void)display; (void)png; (void)length; (void)action; (void)scrolling;
    int w = box.right - box.left, h = box.bottom - box.top;
    if (px && !text_job.queued) text_job.queued = win_ocr_recognize_async(ctx,px,w,h,w,text_ready,NULL);
    return text_job.queued;
}

static int recognize(win_context_t *win, request_t *req, HWND caller) {
    if (text_job.caller || win->ocr_job || !snip_core_settings().ocr_enabled) return FAILED_REQUEST;
    if (req->flags & REGION && !valid_rect(req->rect)) return BAD_ARGUMENT;
    if (*req->path && !local_image(req->path,false)) return BAD_ARGUMENT;
    text_job.caller = caller;
    text_job.win = win;
    text_job.copy = req->verb == COPY_OCR;
    text_job.json = req->flags & JSON;
#if SNIP_HAS_MCP
    memcpy(text_job.agent,req->agent,sizeof(req->agent));
#endif
    if (*req->path) {
        extern bool win_read_image(const WCHAR *, snip_capture_sink_t, void *);
        win_read_image(req->path,recognize_pixels,win);
    } else if (req->flags & SNIP_ARG_SELECTION) {
        snip_core_cli_export(recognize_pixels,win);
    } else if (req->flags & (FULL|REGION)) {
        snip_core_capture_to(req->flags & FULL,req->flags & REGION ? &req->rect : NULL,recognize_pixels,win);
    }
    if (text_job.queued) return PENDING;
    memset(&text_job,0,sizeof(text_job));
    return FAILED_REQUEST;
}
#endif

static int dispatch(win_context_t *win, request_t *req, HWND caller) {
    if ((!SNIP_HAS_RECORD && req->verb == SNIP_CMD_RECORD) ||
        (!SNIP_HAS_OCR && (req->verb == OCR || req->verb == COPY_OCR))) return BAD_ARGUMENT;
    if (req->flags & ~(FULL|REGION|CLIP|AS_PIN|ONCE|WAIT|JSON|BACKEND|FOLDER|SNIP_ARG_GIF|SNIP_ARG_SELECTION|SNIP_ARG_NETWORK)) return BAD_ARGUMENT;
#if SNIP_HAS_OCR
    bool uses_ocr = req->verb == OCR || req->verb == COPY_OCR ||
        (req->verb == SNIP_CMD_PINS && req->page == SNIP_CLI_PIN_OCR) ||
        (req->verb == SNIP_CMD_EDIT && (req->page == SNIP_OCR || req->page == SNIP_OCR_COPY));
    if (uses_ocr && snip_core_ocr_options().engine >= SNIP_OCR_UMI && !(req->flags & SNIP_ARG_NETWORK))
        return send_reply(caller,FAILED_REQUEST,req->flags & JSON ?
            "{\"ok\":false,\"error\":\"OCR requires network permission\"}\n" : "OCR requires --allow-network\n");
#endif
    DWORD mode = req->flags & BACKEND;
    if (mode && (mode == BACKEND || req->verb != START)) return BAD_ARGUMENT;
    switch (req->verb) {
    case START:
        if (win->transient) return FAILED_REQUEST;
        if (!snip_core_override_hotkeys(req->keys)) return BAD_ARGUMENT;
        if (win->prefs_hwnd) InvalidateRect(win->prefs_hwnd, NULL, FALSE);
        if (mode) {
            client.flags = mode;
            win_capture_set_fast(mode == FORCE_DXGI);
        }
        /* fall through */
    case STATUS: return status(win,req,caller);
    case QUIT:
        pending.caller = NULL;
        PostQuitMessage(0);
        return OK;
    case SETTINGS:
        if (req->page > 10 || (!SNIP_HAS_RECORD && req->page == 3) ||
            (!SNIP_HAS_OCR && (req->page == 5 || req->page == 10)) ||
            (!SNIP_HAS_UPDATE && req->page == 8)) return BAD_ARGUMENT;
        snip_core_prefs_set_page(req->page == 10 ? 5 : req->page);
        snip_core_on_action(SNIP_ACTION_OPEN_SETTINGS);
#if SNIP_HAS_OCR
        if (req->page == 10) win_ocr_manage(win, true);
#endif
        return OK;
    case SNIP_CMD_PINS:
        if (req->page == 11) {
            win_pin_toggle_all(win);
            return OK;
        }
        return req->page >= 1 && req->page <= 10 && win_pin_action(win,req->page) ? OK : FAILED_REQUEST;
    case SNIP_CMD_SELECT:
        if (!valid_rect(req->rect) || win_long_active()) return BAD_ARGUMENT;
        return snip_core_cli_select(req->rect) ? OK : FAILED_REQUEST;
    case SNIP_CMD_DRAW:
        return snip_core_cli_draw(&req->draw) ? OK : FAILED_REQUEST;
    case SNIP_CMD_EXPORT:
        if (!*req->path || !local_image(req->path,false)) return BAD_ARGUMENT;
        return snip_core_cli_export(export_image,req->path) ? OK : FAILED_REQUEST;
    case SNIP_CMD_EDIT:
        return snip_core_cli_edit(req->page) ? OK : FAILED_REQUEST;
    case SNIP_CMD_LONG:
    case SNIP_CMD_SAVE_WINDOW:
    case SNIP_CMD_SAVE_SCREEN:
        if (snip_core_is_capturing() || win_long_active()) return FAILED_REQUEST;
        snip_core_on_action(req->verb == SNIP_CMD_LONG ? SNIP_ACTION_LONG_CAPTURE :
                            req->verb == SNIP_CMD_SAVE_WINDOW ? SNIP_ACTION_SAVE_WINDOW : SNIP_ACTION_SAVE_SCREEN);
        return req->verb != SNIP_CMD_LONG || snip_core_is_capturing() ? OK : FAILED_REQUEST;
#if SNIP_HAS_RECORD
    case SNIP_CMD_RECORD: {
        int state = win_record_state();
        if (req->page == SNIP_CLI_STATUS) {
            char buf[48];
            _snprintf(buf,sizeof(buf),req->flags & JSON ? "{\"recording\":%d}\n" : "%d\n",state);
            return send_reply(caller,OK,buf);
        }
        if (req->page == SNIP_CLI_SELECT || req->page == SNIP_CLI_START) {
            if (state || snip_core_is_capturing() || win_long_active()) return FAILED_REQUEST;
            bool gif = req->flags & SNIP_ARG_GIF;
            if (req->page == SNIP_CLI_SELECT) {
                snip_core_on_action(gif ? SNIP_ACTION_RECORD_GIF : SNIP_ACTION_RECORD_SCREEN);
                return snip_core_is_capturing() ? OK : FAILED_REQUEST;
            }
            if (!movie_path(req->path,gif) || ((req->flags & REGION) && !valid_rect(req->rect))) return BAD_ARGUMENT;
            return win_record_cli(win,req->flags & REGION ? &req->rect : NULL,gif,req->path) ? OK : FAILED_REQUEST;
        }
        if ((req->page == SNIP_CLI_STOP && state > 0) ||
            (req->page == SNIP_CLI_PAUSE && state == SNIP_REC_CAN_PAUSE) ||
            (req->page == SNIP_CLI_RESUME && state == SNIP_REC_CAN_RESUME)) {
            win_record_command(req->page == SNIP_CLI_STOP);
            return OK;
        }
        return FAILED_REQUEST;
    }
#endif
    case PIN: {
        SIZE size;
        if (!local_image(req->path,false)) return BAD_ARGUMENT;
        if (!win_pin_open(win,req->path,&size)) return *req->path ? FAILED_REQUEST : EMPTY;
        char text[96];
        _snprintf(text,sizeof(text),req->flags&JSON ? "{\"ok\":true,\"width\":%ld,\"height\":%ld}\n" : "%ld x %ld\n",size.cx,size.cy);
        return send_reply(caller,OK,text);
    }
#if SNIP_HAS_OCR
    case OCR: case COPY_OCR:
        if (*req->path || req->flags & (FULL|REGION|SNIP_ARG_SELECTION)) return recognize(win,req,caller);
        /* fall through */
#endif
    case PICK:
        if (snip_core_is_capturing()) return FAILED_REQUEST;
        snip_core_on_action(req->verb == PICK ? SNIP_ACTION_COLOR_PICK :
                            req->verb == OCR ? SNIP_ACTION_OCR_SHOW : SNIP_ACTION_OCR_COPY);
#if SNIP_HAS_OCR
        if (req->verb != PICK) win_ocr_prepare(win);
#endif
        return snip_core_is_capturing() ? OK : FAILED_REQUEST;
    case CAPTURE: {
        if (pending.request.verb || win_long_active() || snip_core_is_capturing()) return FAILED_REQUEST;
        if (!local_image(req->path,(req->flags & FOLDER)!=0)) return BAD_ARGUMENT;
        if (req->flags & REGION) {
            snip_rect_t *r = &req->rect;
            if (req->flags & FULL || !valid_rect(*r)) return BAD_ARGUMENT;
            int x = GetSystemMetrics(SM_XVIRTUALSCREEN), y = GetSystemMetrics(SM_YVIRTUALSCREEN);
            r->left = max(x,r->left);
            r->top = max(y,r->top);
            r->right = min(x+GetSystemMetrics(SM_CXVIRTUALSCREEN),r->right);
            r->bottom = min(y+GetSystemMetrics(SM_CYVIRTUALSCREEN),r->bottom);
            if (!valid_rect(*r)) return BAD_ARGUMENT;
        }
        pending.request = *req;
        pending.caller = (req->flags & (FULL|REGION|WAIT)) ? caller : NULL;
        win->capture_path = pending.request.path;
        if (!snip_core_capture_to((req->flags&FULL)!=0, req->flags&REGION ? &req->rect : NULL, captured,win)) {
            win->capture_path = NULL;
            memset(&pending, 0, sizeof(pending));
            return FAILED_REQUEST;
        }
        if (!pending.request.verb) return result;
        return pending.caller ? PENDING : OK;
    }
    default: return BAD_ARGUMENT;
    }
}

LRESULT win_cli_receive(win_context_t *win, HWND caller, const COPYDATASTRUCT *data) {
    if (!caller || !data || data->dwData != CLI_TAG || data->cbData != sizeof(request_t) || !data->lpData) return 0;
    request_t req;
    memcpy(&req,data->lpData,sizeof(req));
    daemon = win->daemon_hwnd;
    if (serving && req.verb == CAPTURE) {
        serving = false;
        KillTimer(daemon, TIMER_LAUNCH);
        PostMessageW(daemon, WM_NULL, 0, 0);
    }
#if SNIP_HAS_MCP
    if (req.agent[ARRAYSIZE(req.agent)-1] || (req.agent[0] && !snip_core_mcp_enabled())) return FAILED_REQUEST + 1;
#else
    if (req.agent[0]) return FAILED_REQUEST + 1;
#endif
    int code = dispatch(win,&req,caller);
#if SNIP_HAS_MCP
    if (req.agent[0] && !req.agent[ARRAYSIZE(req.agent)-1])
        win_mcp_notice(req.agent[0] == 1 ? L"" : req.agent);
#endif
    return code + 1;
}

bool win_cli_finished(win_context_t *win) {
    return win->transient && !serving && !pending.request.verb && !win_notice_pending() &&
           !win_ocr_visible() && !win->pin_count && !win->ocr_job && !win->ocr_downloading &&
           !snip_core_is_capturing() && !win_record_state() && !win_long_active() && !IsWindowVisible(win->prefs_hwnd);
}

#if SNIP_HAS_MCP
#include "../../automation/stdio.h"
#include <objbase.h>
#include <io.h>
#include <fcntl.h>

static bool mcp_executable(char *path, int cap) {
    wchar_t exe[MAX_PATH];
    DWORD len = GetModuleFileNameW(NULL, exe, MAX_PATH);
    return len && len < MAX_PATH && win_utf8(exe,path,cap);
}

bool win_mcp_copy_config(void) {
    char path[MAX_PATH * 3], text[2048];
    if (!mcp_executable(path,sizeof(path))) return false;
    size_t n = snip_mcp_config(path,text,sizeof(text));
    return n && win_clipboard_write_text(NULL,text,n);
}

int win_mcp_main(int n, wchar_t **av) {
    int mode = n == 2 ? 0 : n != 3 ? -1 : eq(av[2],L"config") ? 1 : eq(av[2],L"tools") ? 2 : -1;
    if (mode < 0) return BAD_ARGUMENT;
    char path[MAX_PATH * 3];
    if (!mcp_executable(path,sizeof(path))) return FAILED_REQUEST;
    if (mode && GetFileType(GetStdHandle(STD_OUTPUT_HANDLE)) == FILE_TYPE_UNKNOWN &&
        AttachConsole(ATTACH_PARENT_PROCESS)) {
        if (!freopen("CONOUT$", "w", stdout)) return FAILED_REQUEST;
    }
    _setmode(_fileno(stdout), _O_BINARY);
    return mcp_serve(path, mode);
}

/* Run the same typed IPC as a CLI client. No shell commands or arbitrary
 * options arrive across the protocol. A fresh directory isolates each image. */
bool snip_mcp_exchange(int argc, const char *const *args, const char *agent, bool snapshot, mcp_result_t *out) {
    wchar_t words[16][1024], *av[16];
    if (argc < 2 || argc > 16) return false;
    for (int i = 0; i < argc; ++i) {
        av[i] = words[i];
        if (!win_wide(args[i],av[i],1024)) return false;
    }
    client = (request_t){.flags = JSON};
    reply[0] = 0;
    result = PENDING;
    if (parse(argc,av) != -1) return false;
    if (!*agent || !win_wide(agent,client.agent,ARRAYSIZE(client.agent))) client.agent[0] = 1;
    WCHAR dir[MAX_PATH];
    if (snapshot) {
        client.flags &= ~CLIP;
        for (int i = 2; i < argc; ++i) if (eq(av[i], L"--clip")) client.flags |= CLIP;
        DWORD len = GetTempPathW(MAX_PATH,dir);
        GUID id;
        if (!len || len > MAX_PATH - 60 || FAILED(CoCreateGuid(&id))) return false;
        if (!StringFromGUID2(&id,dir + len, MAX_PATH - len) || !CreateDirectoryW(dir,NULL)) return false;
        wsprintfW(client.path,L"%s\\shot.png",dir);
    }
    int code = forward();
    bool ok = code == OK;
    if (snapshot) {
        if (ok) ok = mcp_png(out,_wfopen(client.path,L"rb"));
        DeleteFileW(client.path);
        RemoveDirectoryW(dir);
    } else if (*reply) strcpy(out->json,reply);
    else if (code == NOT_RUNNING) strcpy(out->json,"{\"running\":false}");
    return ok || (code == NOT_RUNNING && client.verb == STATUS);
}
#endif
