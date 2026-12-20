#include <JavaScriptCore/JavaScriptCore.h>

JSGlobalContextRef flint_context(void);
char *flint_eval(JSGlobalContextRef context, const char *source, int *failed);
