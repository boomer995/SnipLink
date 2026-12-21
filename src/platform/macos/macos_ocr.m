/*
 * macos_ocr.m
 *
 * The optional OCR-2 package lives outside the signed app. Check the release
 * before unpacking and the four inputs again before starting a worker.
 * The serial queue owns the worker, its socket and all changes on disk.
 */

#import "macos_platform.h"
#import <CommonCrypto/CommonDigest.h>
#import <Vision/Vision.h>
#import <Security/Security.h>
#import <ImageIO/ImageIO.h>
#include <errno.h>
#include <fcntl.h>
#include <stdio.h>
#include <sys/socket.h>
#include <sys/stat.h>
#include <unistd.h>

#define OCR_RELEASE @"https://github.com/MrTangLuyao/sniplite-ocr/releases/download/ocr-2/"

static const struct {
    const char *name, *source;
    size_t size;
    const char *digest;
} extra_models[] = {
    { "PP-OCRv6_rec_small.onnx", "https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v3.10.0/onnx/PP-OCRv6/rec/PP-OCRv6_rec_small.onnx", 21234383,
      "6f327246b50388f3c176ae304bd95767ea6dc0c9ae92153ef8cbe210b3c14884" },
    { "korean_PP-OCRv5_rec_mobile.onnx", "https://www.modelscope.cn/models/RapidAI/RapidOCR/resolve/v3.10.0/onnx/PP-OCRv5/rec/korean_PP-OCRv5_rec_mobile.onnx", 13488748,
      "cd6e2ea50f6943ca7271eb8c56a877a5a90720b7047fe9c41a2e541a25773c9b" },
};

static NSURL *packed_ocr(void) {
    return [NSBundle.mainBundle URLForResource:@"sniplite_ocr_macos_arm64" withExtension:@"zip"];
}

static const struct {
    const char *name;
    size_t size;
    const char *digest;
} resources[] = {
    { "sniplite-ocr", 69088, "ddf222b1c3df422da619a90beafe5df00eadb22874928ce9154218013587297a" },
    { "libonnxruntime.1.dylib", 37078368, "ba0a017179df8e7b31f261b59c3c17f3aad62c488fa156acb4251e9186701ad7" },
    { "PP-OCRv6_det_tiny.onnx", 1829618, "f42c0fbd294d95eac1a550e131b277dac97462c8025fa4b6c3cec1b7894bd3d5" },
    { "PP-OCRv6_rec_tiny.onnx", 4489813, "e16e242de5937ad92609223f19bc2aff3727ee40b095f996907c24749bad251b" },
};

static dispatch_queue_t worker_queue(void) {
    static dispatch_queue_t queue;
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        queue = dispatch_queue_create("sniplite.ocr", dispatch_queue_attr_make_with_qos_class(
            DISPATCH_QUEUE_SERIAL, QOS_CLASS_USER_INITIATED, 0));
    });
    return queue;
}

static NSURL *ocr_directory;

static NSURL *module_directory(void) {
    if (!ocr_directory) {
        NSURL *root = [NSFileManager.defaultManager URLsForDirectory:NSApplicationSupportDirectory
                                                         inDomains:NSUserDomainMask].firstObject;
        ocr_directory = [root URLByAppendingPathComponent:@"SnipLink/ocr-2" isDirectory:NO];
    }
    return ocr_directory;
}

static BOOL matches(NSURL *file, size_t size, const char *expected) {
    NSData *data = [NSData dataWithContentsOfURL:file options:NSDataReadingMappedAlways error:NULL];
    unsigned char sha[CC_SHA256_DIGEST_LENGTH];
    if (data.length != size || !CC_SHA256(data.bytes, (CC_LONG)size, sha)) return NO;
    static const char hex[] = "0123456789abcdef";
    for (size_t i = 0; i < sizeof sha; i++)
        if (hex[sha[i] >> 4] != expected[2*i] || hex[sha[i] & 15] != expected[2*i+1]) return NO;
    return YES;
}

/* On startup only read metadata. Hashing the models and runtime is confined
 * to the worker queue, and is not repeated for a live session. */
static BOOL available(NSURL *dir, unsigned model, BOOL verify) {
    struct stat st;
    if (!dir || lstat(dir.path.fileSystemRepresentation, &st) || !S_ISDIR(st.st_mode)) return NO;
    for (size_t i = 0; i < sizeof resources / sizeof *resources; i++) {
        NSURL *file = [dir URLByAppendingPathComponent:@(resources[i].name)];
        if (lstat(file.fileSystemRepresentation, &st) || !S_ISREG(st.st_mode) ||
            (size_t)st.st_size != (i == 3 && model ? extra_models[model-1].size : resources[i].size) ||
            (!i && !(st.st_mode & S_IXUSR)) ||
            (verify && !matches(file, st.st_size, i == 3 && model ? extra_models[model-1].digest : resources[i].digest))) return NO;
    }
    return YES;
}

static NSTask *worker;
static int channel = -1;
static unsigned generation;

static void stop_worker(void) {
    if (channel >= 0) close(channel);
    channel = -1;
    worker = nil;
    generation++;
}

static BOOL start_worker(NSURL *dir, unsigned model) {
    static unsigned loaded;
    if (worker.running && loaded == model) return YES;
    stop_worker();
    if (!available(dir, model, YES)) return NO;
    loaded = model;
    int pair[2];
    if (socketpair(AF_UNIX, SOCK_STREAM, 0, pair)) return NO;
    int one = 1;
    struct timeval timeout = { .tv_sec = 60 };
    NSFileHandle *child = [[NSFileHandle alloc] initWithFileDescriptor:pair[1] closeOnDealloc:YES];
    NSTask *task = [NSTask new];
    task.executableURL = [dir URLByAppendingPathComponent:@(resources[0].name)];
    task.standardInput = child;
    task.standardOutput = child;
    BOOL launched = fcntl(pair[0], F_SETFD, FD_CLOEXEC) == 0 &&
        !setsockopt(pair[0], SOL_SOCKET, SO_NOSIGPIPE, &one, sizeof one) &&
        !setsockopt(pair[0], SOL_SOCKET, SO_SNDTIMEO, &timeout, sizeof timeout) &&
        !setsockopt(pair[0], SOL_SOCKET, SO_RCVTIMEO, &timeout, sizeof timeout) &&
        [task launchAndReturnError:NULL];
    [child closeAndReturnError:NULL];
    if (!launched) {
        close(pair[0]);
        return NO;
    }
    worker = task;
    channel = pair[0];
    return YES;
}

/* Preserve unknown files if the directory has been used for anything else. */
static BOOL owned_directory(NSURL *dir) {
    struct stat st;
    if (lstat(dir.path.fileSystemRepresentation, &st) || !S_ISDIR(st.st_mode)) return NO;
    NSArray *files = [NSFileManager.defaultManager contentsOfDirectoryAtPath:dir.path error:NULL];
    if (!files) return NO;
    NSArray *notices = @[@"LICENSE-onnxruntime.txt", @"LICENSE-PaddleOCR.txt", @"LICENSE-sniplite.txt",
                         @"ThirdPartyNotices-onnxruntime.txt", @"NOTICE.txt", @".DS_Store"];
    for (NSString *name in files) {
        if (lstat([dir URLByAppendingPathComponent:name].fileSystemRepresentation, &st) ||
            !S_ISREG(st.st_mode)) return NO;
        BOOL known = [notices containsObject:name];
        for (size_t i = 0; !known && i < sizeof resources / sizeof *resources; i++)
            known = [name isEqualToString:@(resources[i].name)];
        if (!known) return NO;
    }
    return YES;
}

static BOOL install_module(NSURL *dir, NSURL *zip) {
    if (!dir || !matches(zip, 15782494, "02cb21163e98f46fb746a5580d4b64b060cff6e8f794a536e22ae6280ec86c8b"))
        return NO;
    NSFileManager *fm = NSFileManager.defaultManager;
    NSURL *stage = [dir.URLByDeletingLastPathComponent URLByAppendingPathComponent:NSUUID.UUID.UUIDString];
    if (![fm createDirectoryAtURL:stage withIntermediateDirectories:YES
                      attributes:@{NSFilePosixPermissions: @0700} error:NULL]) return NO;
    NSTask *task = [NSTask new];
    task.executableURL = [NSURL fileURLWithPath:@"/usr/bin/unzip"];
    task.arguments = @[@"-q", zip.path, @"-d", stage.path];
    task.standardInput = NSFileHandle.fileHandleWithNullDevice;
    BOOL ok = [task launchAndReturnError:NULL];
    if (ok) {
        [task waitUntilExit];
        NSURL *source = [stage URLByAppendingPathComponent:@"ocr"];
        ok = !task.terminationStatus && available(source, 0, YES);
        if (ok) {
            stop_worker();
            int mode = owned_directory(dir) ? RENAME_SWAP : RENAME_EXCL;
            ok = renamex_np(source.fileSystemRepresentation, dir.fileSystemRepresentation, mode) == 0;
        }
    }
    [fm removeItemAtURL:stage error:NULL];
    return ok;
}

static BOOL remove_module(NSURL *dir) {
    if (!dir || !owned_directory(dir)) return NO;
    stop_worker();
    return [NSFileManager.defaultManager removeItemAtURL:dir error:NULL];
}

/* Preferences and completion blocks run on the main thread. */
static BOOL installing, removing, failed;
static unsigned pending_ocr, last_model;

static NSURL *model_directory(unsigned model) {
    NSURL *base = module_directory();
    if (!model) return base;
    NSString *name = [NSString stringWithFormat:@"ocr-2-%u", model];
    return [base.URLByDeletingLastPathComponent URLByAppendingPathComponent:name];
}

/* The original worker expects fixed names next to its executable. Use
 * hard links for the verified runtime and detector. No second download. */
static BOOL install_model(unsigned model, NSURL *file) {
    if (!model || model > 2 || !available(module_directory(), 0, YES) ||
        !matches(file, extra_models[model - 1].size, extra_models[model - 1].digest)) return NO;
    NSFileManager *fm = NSFileManager.defaultManager;
    NSURL *dir = model_directory(model);
    NSURL *stage = [dir.URLByDeletingLastPathComponent URLByAppendingPathComponent:NSUUID.UUID.UUIDString];
    if (![fm createDirectoryAtURL:stage withIntermediateDirectories:YES
                      attributes:@{NSFilePosixPermissions: @0700} error:NULL]) return NO;
    BOOL ok = YES;
    for (unsigned i = 0; ok && i < 4; i++) {
        NSURL *target = [stage URLByAppendingPathComponent:@(resources[i].name)];
        if (i == 3) ok = [fm copyItemAtURL:file toURL:target error:NULL];
        else {
            NSURL *src = [module_directory() URLByAppendingPathComponent:@(resources[i].name)];
            ok = [fm linkItemAtURL:src toURL:target error:NULL];
        }
    }
    if (ok && available(stage, model, YES)) {
        stop_worker();
        ok = renamex_np(stage.fileSystemRepresentation, dir.fileSystemRepresentation,
                        owned_directory(dir) ? RENAME_SWAP : RENAME_EXCL) == 0;
    } else ok = NO;
    [fm removeItemAtURL:stage error:NULL];
    return ok;
}

bool macos_ocr_active(void) {
    return installing || removing || pending_ocr;
}

int macos_ocr_refresh(void) {
    unsigned model = snip_core_ocr_options().engine;
    int state = model >= SNIP_OCR_SYSTEM ? 4 : installing ? 2 : removing ? 0 :
        (failed && last_model == model) ? 3 : (!model && packed_ocr()) ? 4 :
        available(model_directory(model), model, NO);
    snip_core_ocr_state(state);
    return state == 4 ? 1 : state;
}

static void finish_change(BOOL ok) {
    dispatch_async(dispatch_get_main_queue(), ^{
        failed = installing && !ok;
        installing = removing = NO;
        macos_preferences_refresh();
        if (!ok) macos_notice(macos_label("Could not change the OCR files."));
    });
}

static void fetch_model(unsigned model, BOOL fallback) {
    NSString *asset = model ? @(extra_models[model - 1].name) : @"sniplite_ocr_macos_arm64.zip";
    NSString *url = fallback ? (model ? @(extra_models[model - 1].source) :
        @"https://github.com/MrTangLuyao/sniplite/releases/download/ocr-2/sniplite_ocr_macos_arm64.zip") :
        [OCR_RELEASE stringByAppendingString:asset];
    NSMutableURLRequest *request = [NSMutableURLRequest requestWithURL:[NSURL URLWithString:url]
        cachePolicy:NSURLRequestReloadIgnoringLocalCacheData timeoutInterval:60];
    [request setValue:@"sniplite" forHTTPHeaderField:@"User-Agent"];
    NSURLSessionDownloadTask *task = [NSURLSession.sharedSession downloadTaskWithRequest:request completionHandler:
        ^(NSURL *file, NSURLResponse *response, NSError *error) {
            if (error || !file || ![response isKindOfClass:NSHTTPURLResponse.class] ||
                [(NSHTTPURLResponse *)response statusCode] != 200 || ![response.URL.scheme isEqualToString:@"https"]) {
                if (!fallback) fetch_model(model, YES);
                else finish_change(NO);
                return;
            }
            dispatch_sync(worker_queue(), ^{
                BOOL ok = model ? install_model(model, file) : install_module(module_directory(), file);
                if (ok && !model && last_model) fetch_model(last_model, NO);
                else finish_change(ok);
            });
        }];
    unsigned kind = !model && last_model ? SNIP_DOWNLOAD_BASE : SNIP_DOWNLOAD_OCR;
    macos_download(task, kind, model ? (uint32_t)extra_models[model - 1].size : 0);
}

void macos_ocr_change(BOOL install) {
    unsigned model = snip_core_ocr_options().engine;
    if (installing || removing || pending_ocr || model >= SNIP_OCR_SYSTEM) return;
    NSURL *dir = model_directory(model);
    last_model = model;
    if (!install) {
        removing = YES;
        macos_preferences_refresh();
        dispatch_async(worker_queue(), ^{ finish_change(remove_module(dir)); });
        return;
    }
    installing = YES;
    macos_preferences_refresh();
    dispatch_async(worker_queue(), ^{
        if (model && !available(module_directory(), 0, NO)) {
            NSURL *zip = packed_ocr();
            if (!zip) return fetch_model(0, NO);
            if (!install_module(module_directory(), zip)) return finish_change(NO);
        }
        fetch_model(model, NO);
    });
}

static NSData *exchange(NSData *request) {
    const uint8_t *p = request.bytes;
    for (size_t left = request.length; left;) {
        ssize_t n = write(channel, p, left);
        if (n < 0 && errno == EINTR) continue;
        if (n <= 0) return nil;
        p += n;
        left -= n;
    }
    uint8_t buffer[8192];
    NSMutableData *line = [NSMutableData data];
    while (line.length < 16 * 1024 * 1024) {
        ssize_t n = read(channel, buffer, sizeof buffer);
        if (n < 0 && errno == EINTR) continue;
        if (n <= 0) return nil;
        [line appendBytes:buffer length:(size_t)n];
        if (buffer[n-1] == '\n') return line;
    }
    return nil;
}

/* The worker has already sorted the boxes into reading order. Use the
 * shared formatter for tables, keeping the same cutoff as Windows. */
static NSData *format_rows(NSData *data, int w, int h, BOOL table) {
    __attribute__((objc_precise_lifetime)) NSArray *rows =
        [NSJSONSerialization JSONObjectWithData:data options:0 error:NULL];
    if (![rows isKindOfClass:NSArray.class] || rows.count > 4000) return nil;
    if (!rows.count) return NSData.data;

    size_t count = rows.count;
    table = table && count > 1 && count <= 1024;
    size_t bytes = count * (sizeof(snip_rect_t) + sizeof(char *) + sizeof(size_t));
    snip_rect_t *rects = malloc(bytes);
    if (!rects) return nil;
    const char **texts = (const char **)(rects + count);
    size_t *lens = (size_t *)(texts + count);
    NSData *result = nil;
    size_t cap = 1;
    for (size_t i = 0; i < count; ++i) {
        NSArray *row = rows[i];
        if (![row isKindOfClass:NSArray.class] || row.count != 5 ||
            ![row[4] isKindOfClass:NSString.class]) goto done;
        for (int j = 0; j < 4; ++j)
            if (![row[j] isKindOfClass:NSNumber.class]) goto done;
        snip_rect_t r = { [row[0] intValue], [row[1] intValue], [row[2] intValue], [row[3] intValue] };
        if (r.left < 0 || r.top < 0 || r.right > w || r.bottom > h ||
            r.left >= r.right || r.top >= r.bottom) goto done;
        rects[i] = r;
        texts[i] = [row[4] UTF8String];
        lens[i] = [row[4] lengthOfBytesUsingEncoding:NSUTF8StringEncoding];
        if (!texts[i] || !lens[i]) goto done;
        cap += lens[i] + (table ? 65 : 1);
    }

    char *text = malloc(cap);
    if (text) {
        size_t length = table ? snip_core_format_ocr_table(rects, texts, lens, count, text, cap) : 0;
        if (!length) {
            for (size_t i = 0; i < count; i++) {
                if (i) text[length++] = '\n';
                memcpy(text + length, texts[i], lens[i]);
                length += lens[i];
            }
            text[length] = 0;
        }
        result = [NSData dataWithBytesNoCopy:text length:length freeWhenDone:YES];
    }
done:
    free(rects);
    return result;
}

static NSData *recognize(NSURL *dir, NSData *request, int w, int h, BOOL table, unsigned model) {
    if (!model && !available(dir, 0, NO) && packed_ocr() && !install_module(dir, packed_ocr())) return nil;
    if (!start_worker(dir, model)) return nil;
    NSData *line = exchange(request);
    NSData *text = line ? format_rows(line, w, h, table) : nil;
    if (!text) {
        if (worker.running) [worker terminate];
        stop_worker();
        return nil;
    }
    unsigned token = ++generation;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 30 * NSEC_PER_SEC), worker_queue(), ^{
        if (token == generation) stop_worker();
    });
    return text;
}

/* The caller's image expires on return. Send a packed frame over a private
 * socket so cropped pixels never touch the filesystem or network. */
static NSData *frame(const uint32_t *px, int w, int h, int stride) {
    if (!px || w <= 0 || h <= 0 || stride < w || (size_t)w*h > (1u << 28)) return nil;
    size_t bytes = ((size_t)w*h + 2) * sizeof(uint32_t);
    uint32_t *data = malloc(bytes);
    if (!data) return nil;
    data[0] = (uint32_t)w;
    data[1] = (uint32_t)h;
    if (w == stride) memcpy(data + 2, px, (size_t)w*h * sizeof(uint32_t));
    else for (int y = 0; y < h; y++)
        memcpy(data + 2 + (size_t)y*w, px + (size_t)y*stride, (size_t)w * sizeof(uint32_t));
    return [NSData dataWithBytesNoCopy:data length:bytes freeWhenDone:YES];
}

static NSData *vision_text(CGImageRef source, int w, int h, snip_ocr_options_t opts, BOOL table) {
    static const char *tags[] = {"", "en-US", "zh-Hans", "zh-Hant", "ja-JP", "ko-KR", "fr-FR", "de-DE", "es-ES"};
    VNRecognizeTextRequest *request = [VNRecognizeTextRequest new];
    request.recognitionLevel = opts.accurate ? VNRequestTextRecognitionLevelAccurate : VNRequestTextRecognitionLevelFast;
    request.usesLanguageCorrection = opts.accurate;
    if (opts.language) request.recognitionLanguages = @[@(tags[opts.language])];
    else request.automaticallyDetectsLanguage = YES;
    VNImageRequestHandler *handler = [[VNImageRequestHandler alloc] initWithCGImage:source options:@{}];
    if (![handler performRequests:@[request] error:NULL]) return nil;
    NSMutableArray *rows = [NSMutableArray new];
    for (VNRecognizedTextObservation *observation in request.results) {
        NSString *line = [observation topCandidates:1].firstObject.string;
        if (!line.length) continue;
        CGRect box = VNImageRectForNormalizedRect(observation.boundingBox, w, h);
        int x = MAX(0, (int)floor(CGRectGetMinX(box))), y = MAX(0, h - (int)ceil(CGRectGetMaxY(box)));
        int right = MIN(w, (int)ceil(CGRectGetMaxX(box))), bottom = MIN(h, h - (int)floor(CGRectGetMinY(box)));
        if (x < right && y < bottom) [rows addObject:@[@(x), @(y), @(right), @(bottom), line]];
    }
    return format_rows([NSJSONSerialization dataWithJSONObject:rows options:0 error:NULL], w, h, table);
}

@interface SnipOcrTransport : NSObject <NSURLSessionDataDelegate>
@property(nonatomic, strong) NSMutableData *reply;
@property(nonatomic, copy) void (^completion)(void);
@end

@implementation SnipOcrTransport
- (void)URLSession:(NSURLSession *)session task:(NSURLSessionTask *)task didCompleteWithError:(NSError *)error {
    self.completion();
}
- (void)URLSession:(NSURLSession *)session task:(NSURLSessionTask *)task
        willPerformHTTPRedirection:(NSHTTPURLResponse *)response newRequest:(NSURLRequest *)request
        completionHandler:(void (^)(NSURLRequest *))complete {
    complete(nil);
}
- (void)URLSession:(NSURLSession *)session dataTask:(NSURLSessionDataTask *)task didReceiveData:(NSData *)data {
    if (self.reply.length + data.length > 4u << 20) [task cancel];
    else [self.reply appendData:data];
}
@end

static NSMutableDictionary *key_query(unsigned field) {
    if (field != SNIP_FIELD_SPACE && field != SNIP_FIELD_VISION) return nil;
    return [@{(__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
              (__bridge id)kSecAttrService: @"sniplite.ocr",
              (__bridge id)kSecAttrAccount: field == SNIP_FIELD_SPACE ? @"ocr.space" : @"vision.googleapis.com"} mutableCopy];
}

static BOOL valid_key(NSString *value) {
    if (!value.length || value.length > 384) return NO;
    for (NSUInteger i = 0; i < value.length; ++i) {
        unichar c = [value characterAtIndex:i];
        if (c < 33 || c > 126) return NO;
    }
    return YES;
}

bool macos_ocr_key_store(unsigned field, NSString *value) {
    NSMutableDictionary *query = key_query(field);
    if (!query) return NO;
    if (!value) {
        OSStatus result = SecItemDelete((__bridge CFDictionaryRef)query);
        return result == errSecSuccess || result == errSecItemNotFound;
    }
    if (!valid_key(value)) return NO;
    NSDictionary *update = @{(__bridge id)kSecValueData: [value dataUsingEncoding:NSUTF8StringEncoding]};
    OSStatus result = SecItemUpdate((__bridge CFDictionaryRef)query, (__bridge CFDictionaryRef)update);
    if (result == errSecItemNotFound) {
        [query addEntriesFromDictionary:update];
        result = SecItemAdd((__bridge CFDictionaryRef)query, NULL);
    }
    return result == errSecSuccess;
}

static NSString *read_key(BOOL space) {
    NSMutableDictionary *query = key_query(space ? SNIP_FIELD_SPACE : SNIP_FIELD_VISION);
    query[(__bridge id)kSecReturnData] = @YES;
    CFTypeRef value = NULL;
    if (SecItemCopyMatching((__bridge CFDictionaryRef)query, &value) != errSecSuccess) return nil;
    return [[NSString alloc] initWithData:CFBridgingRelease(value) encoding:NSUTF8StringEncoding];
}

/* Only the serial OCR queue waits. Use an ephemeral session, no redirects
 * and a validated numeric address for Umi-OCR. The UI thread never blocks on a network call. */
static NSData *online_text(CGImageRef source, snip_ocr_options_t opts) {
    BOOL umi = opts.engine == SNIP_OCR_UMI, space = opts.engine == SNIP_OCR_SPACE;
    NSString *url = umi ? [NSString stringWithFormat:@"http://%s/api/ocr", opts.umi_ocr_address.text] :
                            space ? @"https://api.ocr.space/parse/image" :
                            @"https://vision.googleapis.com/v1/images:annotate";
    NSMutableURLRequest *request = [NSMutableURLRequest requestWithURL:[NSURL URLWithString:url]];
    request.HTTPMethod = @"POST";
    if (!umi) {
        NSString *key = read_key(space);
        if (!valid_key(key)) return nil;
        [request setValue:key forHTTPHeaderField:space ? @"apikey" : @"X-Goog-Api-Key"];
    }
    [request setValue:space ? @"multipart/form-data; boundary=SnipLiteForm_72D9" : @"application/json" forHTTPHeaderField:@"Content-Type"];
    NSMutableData *png = [NSMutableData data];
    CGImageDestinationRef dest = CGImageDestinationCreateWithData((__bridge CFMutableDataRef)png, CFSTR("public.png"), 1, NULL);
    if (!dest) return nil;
    CGImageDestinationAddImage(dest, source, NULL);
    BOOL ok = CGImageDestinationFinalize(dest);
    CFRelease(dest);
    if (!ok || !png.length || png.length > 16u << 20) return nil;
    NSMutableData *body = [NSMutableData dataWithLength:((png.length + 2) / 3) * 4 + 512];
    body.length = snip_ocr_payload(opts.engine, opts.language, opts.accurate, png.bytes, png.length, body.mutableBytes, body.length);
    if (!body.length) return nil;
    request.HTTPBody = body;
    NSURLSessionConfiguration *config = NSURLSessionConfiguration.ephemeralSessionConfiguration;
    config.timeoutIntervalForResource = 35;
    if (umi) config.connectionProxyDictionary = @{};
    SnipOcrTransport *delegate = [SnipOcrTransport new];
    delegate.reply = [NSMutableData data];
    NSURLSession *session = [NSURLSession sessionWithConfiguration:config delegate:delegate delegateQueue:nil];
    dispatch_semaphore_t done = dispatch_semaphore_create(0);
    NSURLSessionDataTask *task = [session dataTaskWithRequest:request];
    delegate.completion = ^{ dispatch_semaphore_signal(done); };
    [task resume];
    long timeout = dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, 40 * NSEC_PER_SEC));
    [session invalidateAndCancel];
    if (timeout || task.error || ![task.response isKindOfClass:NSHTTPURLResponse.class] ||
        [(NSHTTPURLResponse *)task.response statusCode] != 200 || !delegate.reply.length) return nil;
    NSMutableData *text = [NSMutableData dataWithLength:delegate.reply.length];
    text.length = snip_ocr_reply(opts.engine, delegate.reply.bytes, delegate.reply.length, text.mutableBytes, text.length);
    return text.length ? text : nil;
}

bool macos_ocr_request(const uint32_t *px, int w, int h, int stride, void (^complete)(NSData *)) {
    snip_ocr_options_t opts = snip_core_ocr_options();
    if (opts.engine < SNIP_OCR_SYSTEM && (removing || installing || (failed && last_model == opts.engine))) return false;
    NSData *request = frame(px, w, h, stride);
    if (!request) return false;
    NSURL *dir = opts.engine < SNIP_OCR_SYSTEM ? model_directory(opts.engine) : nil;
    BOOL table = snip_core_settings().ocr_table;
    ++pending_ocr;
    dispatch_async(worker_queue(), ^{
        @autoreleasepool {
            NSData *text = nil;
            if (opts.engine < SNIP_OCR_SYSTEM) text = recognize(dir, request, w, h, table, opts.engine);
            else {
                CGImageRef image = macos_borrow_bgra((const uint32_t *)request.bytes + 2, w, h);
                if (image) {
                    text = opts.engine == SNIP_OCR_SYSTEM ? vision_text(image, w, h, opts, table) : online_text(image, opts);
                    CGImageRelease(image);
                    (void)request.length;
                }
            }
            BOOL broken = !text && dir && !available(dir, opts.engine, YES);
            dispatch_async(dispatch_get_main_queue(), ^{
                --pending_ocr;
                if (broken && !removing && !installing) {
                    last_model = opts.engine;
                    failed = YES;
                    macos_preferences_refresh();
                }
                complete(text);
            });
        }
    });
    return true;
}
