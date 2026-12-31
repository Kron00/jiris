// Stands in for libedgetpu.so.1 in tests/test_detect.py. It takes the edgetpu-custom-op node of a
// real Edge TPU model, like the real library does, and claims that there is one person.
// It is compiled with the TensorFlow headers of the real library, so it also shows that LiteRT and
// a delegate from that version understand each other. It says nothing about a real Coral.
//
// FAKE_EDGETPU: "none" (nothing plugged in), "abort" or "fail" (at the FAKE_EDGETPU_AFTER-th
// picture), or empty (works).
#include <stdlib.h>
#include <string.h>

#include "tensorflow/lite/core/c/common.h"

static int pictures;

static int mode(const char* name) {
  const char* m = getenv("FAKE_EDGETPU");
  return m && !strcmp(m, name);
}

// Like the real library: find the node, and read the program for the Edge TPU that is in it.
static void* init(TfLiteContext* c, const char* buffer, size_t length) {
  const TfLiteDelegateParams* params = (const TfLiteDelegateParams*)buffer;
  TfLiteNode* node;
  TfLiteRegistration* r;
  if (params->nodes_to_replace->size != 1 ||
      c->GetNodeAndRegistration(c, params->nodes_to_replace->data[0], &node, &r) != kTfLiteOk ||
      !node->custom_initial_data || node->custom_initial_data_size < 100000)
    abort();
  return NULL;
}
static void release(TfLiteContext* c, void* buffer) {}
static TfLiteStatus prepare(TfLiteContext* c, TfLiteNode* node) { return kTfLiteOk; }

static TfLiteStatus invoke(TfLiteContext* c, TfLiteNode* node) {
  const char* after = getenv("FAKE_EDGETPU_AFTER");
  if (++pictures > (after ? atoi(after) : 0)) {
    if (mode("abort")) abort();
    if (mode("fail")) {
      c->ReportError(c, "fake: the Coral does not answer");
      return kTfLiteError;
    }
  }
  for (int i = 0; i < node->outputs->size; i++) {
    TfLiteTensor* t = &c->tensors[node->outputs->data[i]];
    int last = t->dims->data[t->dims->size - 1];
    if (last == 4) {  // boxes: no shift against the anchor
      memset(t->data.raw, t->params.zero_point, t->bytes);
    } else {  // scores of the classes. With 91 of them, class 0 is the background
      int low = t->type == kTfLiteInt8 ? -128 : 0;
      memset(t->data.raw, low, t->bytes);
      t->data.raw[last * (t->bytes / last / 2) + (last == 91)] = (char)(low + 255);
    }
  }
  return kTfLiteOk;
}

static TfLiteStatus take(TfLiteContext* c, TfLiteDelegate* delegate) {
  static TfLiteExternalContext external;
  c->SetExternalContext(c, kTfLiteEdgeTpuContext, &external);
  TfLiteIntArray* plan;
  if (c->GetExecutionPlan(c, &plan) != kTfLiteOk) return kTfLiteError;
  for (int i = 0; i < plan->size; i++) {
    TfLiteNode* node;
    TfLiteRegistration* r;
    if (c->GetNodeAndRegistration(c, plan->data[i], &node, &r) != kTfLiteOk) return kTfLiteError;
    if (!r->custom_name || strcmp(r->custom_name, "edgetpu-custom-op")) continue;
    TfLiteIntArray* one = malloc(sizeof(TfLiteIntArray) + sizeof(int));
    one->size = 1;
    one->data[0] = plan->data[i];
    TfLiteRegistration kernel = {0};
    kernel.init = init;
    kernel.free = release;
    kernel.prepare = prepare;
    kernel.invoke = invoke;
    kernel.custom_name = "FakeEdgeTpu";
    kernel.version = 1;
    TfLiteStatus done = c->ReplaceNodeSubsetsWithDelegateKernels(c, kernel, one, delegate);
    free(one);
    return done;
  }
  return kTfLiteError;
}

TfLiteDelegate* tflite_plugin_create_delegate(char** keys, char** values, size_t n,
                                              void (*error)(const char*)) {
  if (mode("none") || n != 1 || strcmp(keys[0], "device")) return NULL;
  if (strcmp(values[0], "usb") && strcmp(values[0], "pci")) return NULL;
  TfLiteDelegate* d = calloc(1, sizeof(TfLiteDelegate));
  d->Prepare = take;
  d->flags = kTfLiteDelegateFlagsAllowDynamicTensors;
  return d;
}

void tflite_plugin_destroy_delegate(TfLiteDelegate* d) { free(d); }
