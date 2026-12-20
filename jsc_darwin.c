#include "jsc_darwin.h"
#include <stdlib.h>

static char *utf8(JSStringRef string) {
    size_t size = JSStringGetMaximumUTF8CStringSize(string);
    char *result = malloc(size);
    if (result) JSStringGetUTF8CString(string, result, size);
    return result;
}

JSGlobalContextRef flint_context(void) {
    return JSGlobalContextCreate(NULL);
}

char *flint_eval(JSGlobalContextRef context, const char *source, int *failed) {
    JSStringRef script = JSStringCreateWithUTF8CString(source);
    JSValueRef exception = NULL;
    JSValueRef value = JSEvaluateScript(context, script, NULL, NULL, 1, &exception);
    JSStringRelease(script);
    *failed = exception != NULL;
    JSStringRef text = JSValueToStringCopy(context, exception ? exception : value, NULL);
    if (!text) return NULL;
    char *result = utf8(text);
    JSStringRelease(text);
    return result;
}
