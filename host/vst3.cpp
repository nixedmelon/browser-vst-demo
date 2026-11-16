#include "vst3.h"

#include "public.sdk/source/vst/hosting/connectionproxy.h"
#include "public.sdk/source/vst/hosting/eventlist.h"
#include "public.sdk/source/vst/hosting/hostclasses.h"
#include "public.sdk/source/vst/hosting/module.h"
#include "public.sdk/source/vst/hosting/parameterchanges.h"
#include "public.sdk/source/vst/hosting/pluginterfacesupport.h"
#include "public.sdk/source/vst/utility/stringconvert.h"
#include "pluginterfaces/base/funknown.h"
#include "pluginterfaces/base/ibstream.h"
#include "pluginterfaces/base/ipluginbase.h"
#include "pluginterfaces/base/smartpointer.h"
#include "pluginterfaces/base/ustring.h"
#include "pluginterfaces/gui/iplugview.h"
#include "pluginterfaces/gui/iplugviewcontentscalesupport.h"
#include "pluginterfaces/vst/ivstaudioprocessor.h"
#include "pluginterfaces/vst/ivstcomponent.h"
#include "pluginterfaces/vst/ivsteditcontroller.h"
#include "pluginterfaces/vst/ivstevents.h"
#include "pluginterfaces/vst/ivsthostapplication.h"
#include "pluginterfaces/vst/ivstmessage.h"
#include "pluginterfaces/vst/ivstparameterchanges.h"
#include "pluginterfaces/vst/ivstprocesscontext.h"
#include "pluginterfaces/vst/vstspeaker.h"

#include <atomic>
#include <chrono>
#include <cstdint>
#include <cstdio>
#include <cstring>
#include <filesystem>
#include <mutex>
#include <poll.h>
#include <string>
#include <vector>

using namespace Steinberg;
using namespace Steinberg::Vst;

namespace {

constexpr uint32_t kMaxBusChannels = 8;

uint64_t now_millis() {
    using namespace std::chrono;
    return duration_cast<milliseconds>(steady_clock::now().time_since_epoch()).count();
}

bool uid_matches(const TUID iid, const FUID& uid) {
    return FUnknownPrivate::iidEqual(iid, uid);
}

void set_error(char* error, size_t error_size, const std::string& message) {
    if (error && error_size) snprintf(error, error_size, "%s", message.c_str());
}

class RunLoop final : public Linux::IRunLoop {
public:
    tresult PLUGIN_API queryInterface(const TUID iid, void** obj) override {
        if (!obj) return kInvalidArgument;
        *obj = nullptr;
        if (uid_matches(iid, FUnknown::iid) || uid_matches(iid, Linux::IRunLoop::iid)) {
            *obj = static_cast<Linux::IRunLoop*>(this);
            addRef();
            return kResultOk;
        }
        return kNoInterface;
    }

    uint32 PLUGIN_API addRef() override {
        return ++ref_count_;
    }

    uint32 PLUGIN_API release() override {
        uint32 value = --ref_count_;
        if (value == 0) delete this;
        return value;
    }

    tresult PLUGIN_API registerEventHandler(Linux::IEventHandler* handler, Linux::FileDescriptor fd) override {
        if (!handler) return kInvalidArgument;
        std::lock_guard<std::mutex> lock(mutex_);
        for (auto& entry : handlers_) {
            if (entry.handler == handler && entry.fd == fd) return kResultOk;
        }
        handlers_.push_back({handler, fd});
        return kResultOk;
    }

    tresult PLUGIN_API unregisterEventHandler(Linux::IEventHandler* handler) override {
        std::lock_guard<std::mutex> lock(mutex_);
        bool removed = false;
        for (auto it = handlers_.begin(); it != handlers_.end();) {
            if (it->handler == handler) {
                it = handlers_.erase(it);
                removed = true;
            } else {
                ++it;
            }
        }
        return removed ? kResultOk : kResultFalse;
    }

    tresult PLUGIN_API registerTimer(Linux::ITimerHandler* handler, Linux::TimerInterval milliseconds) override {
        if (!handler) return kInvalidArgument;
        if (milliseconds == 0) milliseconds = 1;
        std::lock_guard<std::mutex> lock(mutex_);
        for (auto& entry : timers_) {
            if (entry.handler == handler) {
                entry.interval = milliseconds;
                entry.next = now_millis() + milliseconds;
                return kResultOk;
            }
        }
        timers_.push_back({handler, milliseconds, now_millis() + milliseconds});
        return kResultOk;
    }

    tresult PLUGIN_API unregisterTimer(Linux::ITimerHandler* handler) override {
        std::lock_guard<std::mutex> lock(mutex_);
        for (auto it = timers_.begin(); it != timers_.end(); ++it) {
            if (it->handler == handler) {
                timers_.erase(it);
                return kResultOk;
            }
        }
        return kResultFalse;
    }

    void service() {
        std::vector<Linux::ITimerHandler*> due;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            uint64_t now = now_millis();
            for (auto& entry : timers_) {
                if (now >= entry.next) {
                    due.push_back(entry.handler);
                    entry.next = now + entry.interval;
                }
            }
        }
        for (auto* handler : due) handler->onTimer();

        std::vector<pollfd> descriptors;
        std::vector<Linux::IEventHandler*> owners;
        {
            std::lock_guard<std::mutex> lock(mutex_);
            for (auto& entry : handlers_) {
                struct pollfd descriptor;
                memset(&descriptor, 0, sizeof(descriptor));
                descriptor.fd = entry.fd;
                descriptor.events = POLLIN;
                descriptors.push_back(descriptor);
                owners.push_back(entry.handler);
            }
        }
        if (descriptors.empty()) return;
        int ready = poll(descriptors.data(), descriptors.size(), 0);
        if (ready <= 0) return;
        for (size_t index = 0; index < descriptors.size(); index++) {
            if (descriptors[index].revents & (POLLIN | POLLHUP | POLLERR)) {
                owners[index]->onFDIsSet(descriptors[index].fd);
            }
        }
    }

private:
    struct TimerEntry {
        Linux::ITimerHandler* handler;
        uint64_t interval;
        uint64_t next;
    };
    struct HandlerEntry {
        Linux::IEventHandler* handler;
        Linux::FileDescriptor fd;
    };

    std::mutex mutex_;
    std::vector<TimerEntry> timers_;
    std::vector<HandlerEntry> handlers_;
    std::atomic<uint32> ref_count_{1};
};

class MemoryStream final : public IBStream {
public:
    tresult PLUGIN_API queryInterface(const TUID iid, void** obj) override {
        if (!obj) return kInvalidArgument;
        *obj = nullptr;
        if (uid_matches(iid, FUnknown::iid) || uid_matches(iid, IBStream::iid)) {
            *obj = static_cast<IBStream*>(this);
            addRef();
            return kResultOk;
        }
        return kNoInterface;
    }

    uint32 PLUGIN_API addRef() override { return ++ref_count_; }

    uint32 PLUGIN_API release() override {
        // MemoryStream instances live on the caller's stack; never delete here.
        return --ref_count_;
    }

    tresult PLUGIN_API read(void* buffer, int32 numBytes, int32* numBytesRead) override {
        if (numBytes < 0 || (!buffer && numBytes > 0)) return kInvalidArgument;
        int64_t available = static_cast<int64_t>(data_.size()) - position_;
        if (available < 0) available = 0;
        int32_t count = numBytes;
        if (count > available) count = static_cast<int32_t>(available);
        if (count > 0) memcpy(buffer, data_.data() + position_, static_cast<size_t>(count));
        position_ += count;
        if (numBytesRead) *numBytesRead = count;
        return kResultOk;
    }

    tresult PLUGIN_API write(void* buffer, int32 numBytes, int32* numBytesWritten) override {
        if (numBytes < 0 || (!buffer && numBytes > 0)) return kInvalidArgument;
        size_t needed = static_cast<size_t>(position_) + static_cast<size_t>(numBytes);
        if (needed > data_.size()) data_.resize(needed, 0);
        if (numBytes > 0) memcpy(data_.data() + position_, buffer, static_cast<size_t>(numBytes));
        position_ = static_cast<int64_t>(needed);
        if (numBytesWritten) *numBytesWritten = numBytes;
        return kResultOk;
    }

    tresult PLUGIN_API seek(int64 pos, int32 mode, int64* result) override {
        int64_t target = 0;
        switch (mode) {
            case kIBSeekSet:
                target = pos;
                break;
            case kIBSeekCur:
                target = position_ + pos;
                break;
            case kIBSeekEnd:
                target = static_cast<int64_t>(data_.size()) + pos;
                break;
            default:
                return kInvalidArgument;
        }
        if (target < 0) return kInvalidArgument;
        position_ = target;
        if (result) *result = target;
        return kResultOk;
    }

    tresult PLUGIN_API tell(int64* pos) override {
        if (!pos) return kInvalidArgument;
        *pos = position_;
        return kResultOk;
    }

    const std::vector<uint8_t>& data() const { return data_; }

    void reset(const uint8_t* data, size_t size) {
        data_.assign(data, data + size);
        position_ = 0;
    }

private:
    std::vector<uint8_t> data_;
    int64_t position_ = 0;
    std::atomic<uint32> ref_count_{1};
};

class HostContext final : public HostApplication {
public:
    HostContext() : run_loop_(new RunLoop()) {
        if (PlugInterfaceSupport* support = getPlugInterfaceSupport()) {
            support->addPlugInterfaceSupported(Linux::IRunLoop::iid);
        }
    }

    ~HostContext() override {
        run_loop_->release();
    }

    tresult PLUGIN_API queryInterface(const TUID iid, void** obj) override {
        if (uid_matches(iid, Linux::IRunLoop::iid)) {
            if (!obj) return kInvalidArgument;
            *obj = static_cast<Linux::IRunLoop*>(run_loop_);
            run_loop_->addRef();
            return kResultOk;
        }
        return HostApplication::queryInterface(iid, obj);
    }

    tresult PLUGIN_API getName(String128 name) override {
        UString(name, 128).assign("vst-browser-demo");
        return kResultOk;
    }

    RunLoop* run_loop() const { return run_loop_; }

private:
    RunLoop* run_loop_;
};

class PlugFrame final : public IPlugFrame {
public:
    explicit PlugFrame(RunLoop* run_loop) : run_loop_(run_loop) {
        run_loop_->addRef();
    }

    ~PlugFrame() {
        run_loop_->release();
    }

    tresult PLUGIN_API queryInterface(const TUID iid, void** obj) override {
        if (!obj) return kInvalidArgument;
        *obj = nullptr;
        if (uid_matches(iid, FUnknown::iid) || uid_matches(iid, IPlugFrame::iid)) {
            *obj = static_cast<IPlugFrame*>(this);
            addRef();
            return kResultOk;
        }
        if (uid_matches(iid, Linux::IRunLoop::iid)) {
            *obj = static_cast<Linux::IRunLoop*>(run_loop_);
            run_loop_->addRef();
            return kResultOk;
        }
        return kNoInterface;
    }

    uint32 PLUGIN_API addRef() override {
        return ++ref_count_;
    }

    uint32 PLUGIN_API release() override {
        uint32 value = --ref_count_;
        if (value == 0) delete this;
        return value;
    }

    tresult PLUGIN_API resizeView(IPlugView* view, ViewRect* new_size) override {
        if (view && new_size) view->onSize(new_size);
        if (resize_callback && new_size) {
            resize_callback(resize_data,
                            static_cast<uint32_t>(new_size->right - new_size->left),
                            static_cast<uint32_t>(new_size->bottom - new_size->top));
        }
        return kResultOk;
    }

    plugin_gui_resize_fn resize_callback = nullptr;
    void* resize_data = nullptr;

private:
    RunLoop* run_loop_;
    std::atomic<uint32> ref_count_{1};
};

class ComponentHandler final : public IComponentHandler {
public:
    tresult PLUGIN_API queryInterface(const TUID iid, void** obj) override {
        if (!obj) return kInvalidArgument;
        *obj = nullptr;
        if (uid_matches(iid, FUnknown::iid) || uid_matches(iid, IComponentHandler::iid)) {
            *obj = static_cast<IComponentHandler*>(this);
            addRef();
            return kResultOk;
        }
        return kNoInterface;
    }

    uint32 PLUGIN_API addRef() override {
        return ++ref_count_;
    }

    uint32 PLUGIN_API release() override {
        uint32 value = --ref_count_;
        if (value == 0) delete this;
        return value;
    }

    tresult PLUGIN_API beginEdit(ParamID) override { return kResultOk; }
    tresult PLUGIN_API performEdit(ParamID, ParamValue) override { return kResultOk; }
    tresult PLUGIN_API endEdit(ParamID) override { return kResultOk; }
    tresult PLUGIN_API restartComponent(int32) override { return kResultOk; }

private:
    std::atomic<uint32> ref_count_{1};
};

struct AudioBusState {
    bool active = false;
    std::vector<std::vector<float>> channels;
    std::vector<float*> pointers;
};

struct PendingEvent {
    bool note_on;
    int16_t key;
    double velocity;
};

struct PendingParam {
    uint32_t id;
    double value;
};

struct Vst3Instance {
    VST3::Hosting::Module::Ptr module;
    IPtr<IComponent> component;
    IPtr<IEditController> controller;
    IPtr<IAudioProcessor> processor;
    IPtr<IPlugView> view;
    IPtr<ConnectionProxy> component_connection;
    IPtr<ConnectionProxy> controller_connection;
    HostContext* host = nullptr;
    PlugFrame* frame = nullptr;
    ComponentHandler* handler = nullptr;
    bool single_component = false;
    bool active = false;
    bool processing = false;
    bool gui_open = false;
    ViewRect gui_rect{};
    int repaint_ticks = 0;
    int redraw_ticks = 0;
    int32 event_bus = -1;
    double sample_rate = 48000.0;
    uint32_t max_frames = 0;
    double sample_position = 0.0;
    std::vector<AudioBusState> inputs;
    std::vector<AudioBusState> outputs;
    std::vector<AudioBusBuffers> input_buffers;
    std::vector<AudioBusBuffers> output_buffers;
    EventList events;
    ParameterChanges params{256};
    std::vector<PendingEvent> pending_events;
    std::vector<PendingParam> pending_params;
    std::mutex controller_param_mutex;
    std::vector<PendingParam> controller_params;
    plugin_gui_resize_fn resize_callback = nullptr;
    void* resize_data = nullptr;
};

void release_instance(Vst3Instance* instance) {
    if (!instance) return;
    if (instance->view) {
        instance->view->removed();
        instance->view->setFrame(nullptr);
        instance->view = nullptr;
    }
    if (instance->processor && instance->processing) {
        instance->processor->setProcessing(false);
        instance->processing = false;
    }
    if (instance->component && instance->active) {
        instance->component->setActive(false);
        instance->active = false;
    }
    instance->processor = nullptr;
    if (instance->controller && instance->handler) {
        instance->controller->setComponentHandler(nullptr);
    }
    if (instance->component_connection) {
        instance->component_connection->disconnect();
        instance->component_connection = nullptr;
    }
    if (instance->controller_connection) {
        instance->controller_connection->disconnect();
        instance->controller_connection = nullptr;
    }
    if (instance->single_component) {
        instance->controller = nullptr;
        if (instance->component) {
            instance->component->terminate();
            instance->component = nullptr;
        }
    } else {
        if (instance->controller) {
            instance->controller->terminate();
            instance->controller = nullptr;
        }
        if (instance->component) {
            instance->component->terminate();
            instance->component = nullptr;
        }
    }
    if (instance->frame) {
        instance->frame->release();
        instance->frame = nullptr;
    }
    if (instance->handler) {
        instance->handler->release();
        instance->handler = nullptr;
    }
    instance->module.reset();
    delete instance->host;
    instance->host = nullptr;
    delete instance;
}

} // namespace

static plugin_instance_t* vst3_load(const char* plugin_path, const char* plugin_id, char* error, size_t error_size) {
    auto* instance = new Vst3Instance();
    instance->pending_events.reserve(256);
    instance->pending_params.reserve(256);

    std::string module_error;
    std::string module_path = plugin_path;
    std::filesystem::path candidate(plugin_path);
    if (candidate.extension() == ".so") {
        std::filesystem::path contents = candidate.parent_path().parent_path();
        std::filesystem::path bundle = contents.parent_path();
        if (contents.filename() == "Contents" && bundle.extension() == ".vst3") {
            module_path = bundle.string();
        }
    }
    instance->module = VST3::Hosting::Module::create(module_path, module_error);
    if (!instance->module) {
        set_error(error, error_size, module_error.empty() ? "cannot load VST3 module" : module_error);
        release_instance(instance);
        return nullptr;
    }

    const auto& factory = instance->module->getFactory();
    VST3::Hosting::PluginFactory::ClassInfos classes = factory.classInfos();
    VST3::UID class_id{};
    bool found = false;
    bool matched = false;

    if (plugin_id && *plugin_id) {
        for (const auto& info : classes) {
            if (info.category() != kVstAudioEffectClass) continue;
            if (info.name() == plugin_id) {
                class_id = info.ID();
                found = true;
                matched = true;
                break;
            }
        }
    }
    if (!found) {
        for (const auto& info : classes) {
            if (info.category() != kVstAudioEffectClass) continue;
            class_id = info.ID();
            found = true;
            break;
        }
    }
    (void)matched;
    if (!found) {
        set_error(error, error_size, "VST3 module has no audio effect class");
        release_instance(instance);
        return nullptr;
    }

    instance->host = new HostContext();
    instance->frame = new PlugFrame(instance->host->run_loop());
    instance->handler = new ComponentHandler();
    instance->frame->resize_callback = instance->resize_callback;
    instance->frame->resize_data = instance->resize_data;

    factory.setHostContext(static_cast<FUnknown*>(instance->host));

    instance->component = factory.createInstance<IComponent>(class_id);
    if (!instance->component) {
        set_error(error, error_size, "cannot create VST3 component");
        release_instance(instance);
        return nullptr;
    }
    if (instance->component->initialize(static_cast<FUnknown*>(instance->host)) != kResultOk) {
        set_error(error, error_size, "cannot initialize VST3 component");
        release_instance(instance);
        return nullptr;
    }

    IEditController* controller_raw = nullptr;
    instance->single_component =
        instance->component->queryInterface(IEditController::iid, reinterpret_cast<void**>(&controller_raw)) ==
        kResultTrue;
    if (instance->single_component) {
        instance->controller = owned(controller_raw);
    } else {
        TUID controller_id{};
        if (instance->component->getControllerClassId(controller_id) != kResultTrue) {
            set_error(error, error_size, "VST3 component has no controller class");
            release_instance(instance);
            return nullptr;
        }
        instance->controller = factory.createInstance<IEditController>(VST3::UID(controller_id));
        if (!instance->controller) {
            set_error(error, error_size, "cannot create VST3 controller");
            release_instance(instance);
            return nullptr;
        }
        if (instance->controller->initialize(static_cast<FUnknown*>(instance->host)) != kResultOk) {
            set_error(error, error_size, "cannot initialize VST3 controller");
            release_instance(instance);
            return nullptr;
        }

        IConnectionPoint* component_point = nullptr;
        IConnectionPoint* controller_point = nullptr;
        if (instance->component->queryInterface(IConnectionPoint::iid, reinterpret_cast<void**>(&component_point)) !=
                kResultTrue ||
            instance->controller->queryInterface(IConnectionPoint::iid, reinterpret_cast<void**>(&controller_point)) !=
                kResultTrue) {
            if (component_point) component_point->release();
            if (controller_point) controller_point->release();
            set_error(error, error_size, "VST3 component/controller do not expose connection points");
            release_instance(instance);
            return nullptr;
        }
        IPtr<IConnectionPoint> component_connection = owned(component_point);
        IPtr<IConnectionPoint> controller_connection = owned(controller_point);
        instance->component_connection = owned(new ConnectionProxy(component_connection.get()));
        instance->controller_connection = owned(new ConnectionProxy(controller_connection.get()));
        instance->component_connection->connect(controller_connection.get());
        instance->controller_connection->connect(component_connection.get());
    }

    instance->controller->setComponentHandler(instance->handler);

    IAudioProcessor* processor_raw = nullptr;
    if (instance->component->queryInterface(IAudioProcessor::iid, reinterpret_cast<void**>(&processor_raw)) !=
        kResultTrue) {
        set_error(error, error_size, "VST3 component is not an audio processor");
        release_instance(instance);
        return nullptr;
    }
    instance->processor = owned(processor_raw);

    return reinterpret_cast<plugin_instance_t*>(instance);
}

static void vst3_destroy(plugin_instance_t* base) {
    release_instance(reinterpret_cast<Vst3Instance*>(base));
}

static bool vst3_activate(plugin_instance_t* base, double sample_rate, uint32_t max_frames, char* error,
                          size_t error_size) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->component || !instance->processor) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }
    if (instance->active) return true;
    if (max_frames > VST_DEMO_MAX_FRAMES) max_frames = VST_DEMO_MAX_FRAMES;
    if (max_frames == 0) max_frames = VST_DEMO_BLOCK_FRAMES;

    instance->sample_rate = sample_rate;
    instance->max_frames = max_frames;

    const int32_t input_count = instance->component->getBusCount(kAudio, kInput);
    const int32_t output_count = instance->component->getBusCount(kAudio, kOutput);
    if (output_count < 1) {
        set_error(error, error_size, "plugin has no audio outputs");
        return false;
    }

    std::vector<BusInfo> input_info(static_cast<size_t>(input_count));
    std::vector<BusInfo> output_info(static_cast<size_t>(output_count));
    for (int32_t index = 0; index < input_count; index++) {
        instance->component->getBusInfo(kAudio, kInput, index, input_info[index]);
    }
    for (int32_t index = 0; index < output_count; index++) {
        instance->component->getBusInfo(kAudio, kOutput, index, output_info[index]);
    }

    std::vector<SpeakerArrangement> input_arrangements(static_cast<size_t>(input_count), SpeakerArr::kEmpty);
    std::vector<SpeakerArrangement> output_arrangements(static_cast<size_t>(output_count), SpeakerArr::kEmpty);
    for (int32_t index = 0; index < input_count; index++) {
        if (input_info[index].busType == kMain) {
            input_arrangements[index] = input_info[index].channelCount == 1 ? SpeakerArr::kMono : SpeakerArr::kStereo;
        }
    }
    for (int32_t index = 0; index < output_count; index++) {
        if (output_info[index].busType == kMain) {
            output_arrangements[index] =
                output_info[index].channelCount == 1 ? SpeakerArr::kMono : SpeakerArr::kStereo;
        }
    }
    if (instance->processor->setBusArrangements(input_arrangements.data(), input_count,
                                                output_arrangements.data(), output_count) == kResultTrue) {
        for (int32_t index = 0; index < input_count; index++) {
            instance->component->getBusInfo(kAudio, kInput, index, input_info[index]);
        }
        for (int32_t index = 0; index < output_count; index++) {
            instance->component->getBusInfo(kAudio, kOutput, index, output_info[index]);
        }
    }

    instance->inputs.assign(static_cast<size_t>(input_count), AudioBusState{});
    instance->outputs.assign(static_cast<size_t>(output_count), AudioBusState{});
    instance->input_buffers.assign(static_cast<size_t>(input_count), AudioBusBuffers{});
    instance->output_buffers.assign(static_cast<size_t>(output_count), AudioBusBuffers{});

    for (int32_t index = 0; index < input_count; index++) {
        if (input_info[index].busType != kMain) continue;
        if (instance->component->activateBus(kAudio, kInput, index, true) == kResultOk) {
            instance->inputs[index].active = true;
        }
    }
    bool any_output = false;
    for (int32_t index = 0; index < output_count; index++) {
        if (output_info[index].busType != kMain) continue;
        if (instance->component->activateBus(kAudio, kOutput, index, true) == kResultOk) {
            instance->outputs[index].active = true;
            any_output = true;
        }
    }
    if (!any_output) {
        set_error(error, error_size, "plugin has no activatable main output");
        return false;
    }

    const int32_t event_count = instance->component->getBusCount(kEvent, kInput);
    for (int32_t index = 0; index < event_count; index++) {
        if (instance->component->activateBus(kEvent, kInput, index, true) == kResultOk) {
            instance->event_bus = index;
            break;
        }
    }

    for (int32_t index = 0; index < input_count; index++) {
        if (!instance->inputs[index].active) continue;
        uint32_t channels = static_cast<uint32_t>(input_info[index].channelCount);
        if (channels > kMaxBusChannels) channels = kMaxBusChannels;
        if (channels == 0) channels = 1;
        instance->inputs[index].channels.assign(channels, std::vector<float>(max_frames, 0.0f));
        instance->inputs[index].pointers.resize(channels);
        for (uint32_t channel = 0; channel < channels; channel++) {
            instance->inputs[index].pointers[channel] = instance->inputs[index].channels[channel].data();
        }
        instance->input_buffers[index].numChannels = static_cast<int32_t>(channels);
        instance->input_buffers[index].channelBuffers32 = instance->inputs[index].pointers.data();
    }
    for (int32_t index = 0; index < output_count; index++) {
        if (!instance->outputs[index].active) continue;
        uint32_t channels = static_cast<uint32_t>(output_info[index].channelCount);
        if (channels > kMaxBusChannels) channels = kMaxBusChannels;
        if (channels == 0) channels = 2;
        instance->outputs[index].channels.assign(channels, std::vector<float>(max_frames, 0.0f));
        instance->outputs[index].pointers.resize(channels);
        for (uint32_t channel = 0; channel < channels; channel++) {
            instance->outputs[index].pointers[channel] = instance->outputs[index].channels[channel].data();
        }
        instance->output_buffers[index].numChannels = static_cast<int32_t>(channels);
        instance->output_buffers[index].channelBuffers32 = instance->outputs[index].pointers.data();
    }

    ProcessSetup setup{};
    setup.processMode = kRealtime;
    setup.symbolicSampleSize = kSample32;
    setup.maxSamplesPerBlock = static_cast<int32>(max_frames);
    setup.sampleRate = sample_rate;
    if (instance->processor->setupProcessing(setup) != kResultOk) {
        set_error(error, error_size, "VST3 setupProcessing failed");
        return false;
    }
    if (instance->component->setActive(true) != kResultOk) {
        set_error(error, error_size, "VST3 setActive failed");
        return false;
    }
    instance->active = true;
    return true;
}

static bool vst3_start(plugin_instance_t* base, char* error, size_t error_size) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->processor) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }
    if (instance->processing) return true;
    if (instance->processor->setProcessing(true) != kResultOk) {
        set_error(error, error_size, "VST3 setProcessing failed");
        return false;
    }
    instance->processing = true;
    return true;
}

static void vst3_stop(plugin_instance_t* base) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->processor || !instance->processing) return;
    instance->processor->setProcessing(false);
    instance->processing = false;
}

static void vst3_deactivate(plugin_instance_t* base) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance) return;
    vst3_stop(base);
    if (instance->component && instance->active) {
        instance->component->setActive(false);
        instance->active = false;
    }
    instance->inputs.clear();
    instance->outputs.clear();
    instance->input_buffers.clear();
    instance->output_buffers.clear();
    instance->event_bus = -1;
}

static bool vst3_process(plugin_instance_t* base, const float* input, float* output, uint32_t frames, char* error,
                         size_t error_size) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->active || !instance->processor) {
        set_error(error, error_size, "plugin is not active");
        return false;
    }
    if (frames > instance->max_frames) {
        set_error(error, error_size, "block is larger than the activated size");
        return false;
    }

    instance->events.clear();
    instance->params.clearQueue();
    for (const auto& pending : instance->pending_events) {
        Event event{};
        event.busIndex = instance->event_bus >= 0 ? instance->event_bus : 0;
        event.sampleOffset = 0;
        if (pending.note_on) {
            event.type = Event::kNoteOnEvent;
            event.noteOn.channel = 0;
            event.noteOn.pitch = pending.key;
            event.noteOn.tuning = 0.0f;
            event.noteOn.velocity = static_cast<float>(pending.velocity);
            event.noteOn.length = 0;
            event.noteOn.noteId = -1;
        } else {
            event.type = Event::kNoteOffEvent;
            event.noteOff.channel = 0;
            event.noteOff.pitch = pending.key;
            event.noteOff.velocity = 0.0f;
            event.noteOff.noteId = -1;
            event.noteOff.tuning = 0.0f;
        }
        instance->events.addEvent(event);
    }
    for (const auto& pending : instance->pending_params) {
        int32 queue_index = 0;
        IParamValueQueue* queue = instance->params.addParameterData(pending.id, queue_index);
        if (!queue) continue;
        int32 point_index = 0;
        queue->addPoint(0, pending.value, point_index);
    }
    instance->pending_events.clear();
    instance->pending_params.clear();

    if (!instance->inputs.empty() && instance->inputs[0].active) {
        AudioBusState& bus = instance->inputs[0];
        for (size_t channel = 0; channel < bus.channels.size(); channel++) {
            for (uint32_t frame = 0; frame < frames; frame++) {
                if (channel < 2) {
                    bus.channels[channel][frame] = input[frame * 2 + channel];
                } else {
                    bus.channels[channel][frame] = 0.0f;
                }
            }
        }
    }
    for (auto& bus : instance->outputs) {
        if (!bus.active) continue;
        for (auto& channel : bus.channels) {
            memset(channel.data(), 0, frames * sizeof(float));
        }
    }

    ProcessData data{};
    data.processMode = kRealtime;
    data.symbolicSampleSize = kSample32;
    data.numSamples = static_cast<int32>(frames);
    data.numInputs = static_cast<int32>(instance->input_buffers.size());
    data.inputs = instance->input_buffers.empty() ? nullptr : instance->input_buffers.data();
    data.numOutputs = static_cast<int32>(instance->output_buffers.size());
    data.outputs = instance->output_buffers.empty() ? nullptr : instance->output_buffers.data();

    ProcessContext context{};
    context.state = ProcessContext::kPlaying;
    context.sampleRate = instance->sample_rate;
    context.projectTimeSamples = static_cast<TSamples>(instance->sample_position);
    context.tempo = 120.0;
    context.timeSigNumerator = 4;
    context.timeSigDenominator = 4;
    context.continousTimeSamples = static_cast<TSamples>(instance->sample_position);
    data.processContext = &context;

    if (instance->event_bus >= 0) data.inputEvents = &instance->events;
    data.inputParameterChanges = &instance->params;

    if (instance->processor->process(data) != kResultOk) {
        set_error(error, error_size, "VST3 process failed");
        return false;
    }

    if (!instance->outputs.empty() && instance->outputs[0].active && !instance->outputs[0].channels.empty()) {
        const auto& left = instance->outputs[0].channels[0];
        const auto& right =
            instance->outputs[0].channels.size() > 1 ? instance->outputs[0].channels[1] : instance->outputs[0].channels[0];
        for (uint32_t frame = 0; frame < frames; frame++) {
            output[frame * 2] = left[frame];
            output[frame * 2 + 1] = right[frame];
        }
    } else {
        memset(output, 0, frames * 2 * sizeof(float));
    }
    instance->sample_position += frames;
    return true;
}

static void vst3_note_on(plugin_instance_t* base, int16_t key, double velocity) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance) return;
    double scaled = velocity;
    if (scaled < 0.0) scaled = 0.0;
    if (scaled > 1.0) scaled = 1.0;
    instance->pending_events.push_back({true, key, scaled});
}

static void vst3_note_off(plugin_instance_t* base, int16_t key) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance) return;
    instance->pending_events.push_back({false, key, 0.0});
}

static void vst3_set_param(plugin_instance_t* base, uint32_t id, double value) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance) return;
    double scaled = value;
    if (scaled < 0.0) scaled = 0.0;
    if (scaled > 1.0) scaled = 1.0;
    instance->pending_params.push_back({id, scaled});
    {
        // Controllers must be updated on the main thread. The processor still
        // receives the values through IParameterChanges on the audio thread.
        std::lock_guard<std::mutex> lock(instance->controller_param_mutex);
        instance->controller_params.push_back({id, scaled});
    }
}

static uint32_t vst3_param_count(plugin_instance_t* base) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->controller) return 0;
    int32 count = instance->controller->getParameterCount();
    return count > 0 ? static_cast<uint32_t>(count) : 0;
}

static bool vst3_param_info(plugin_instance_t* base, uint32_t index, plugin_param_info_t* info) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->controller || !info) return false;

    ParameterInfo param{};
    if (instance->controller->getParameterInfo(static_cast<int32>(index), param) != kResultOk) return false;

    memset(info, 0, sizeof(*info));
    info->id = param.id;
    info->min_value = 0.0;
    info->max_value = 1.0;
    info->default_value = param.defaultNormalizedValue;
    info->value = instance->controller->getParamNormalized(param.id);
    if (param.stepCount > 0) {
        info->step_count = static_cast<uint32_t>(param.stepCount);
        info->flags |= PLUGIN_PARAM_STEPPED;
    }
    if (param.flags & ParameterInfo::kCanAutomate) info->flags |= PLUGIN_PARAM_AUTOMATABLE;
    if (param.flags & ParameterInfo::kIsReadOnly) info->flags |= PLUGIN_PARAM_READ_ONLY;
    if (param.flags & ParameterInfo::kIsHidden) info->flags |= PLUGIN_PARAM_HIDDEN;
    if (param.flags & ParameterInfo::kIsList) info->flags |= PLUGIN_PARAM_ENUM;
    if (param.flags & ParameterInfo::kIsBypass) info->flags |= PLUGIN_PARAM_BYPASS;

    std::string name = StringConvert::convert(param.title);
    snprintf(info->name, sizeof(info->name), "%s", name.c_str());
    String128 text{};
    if (instance->controller->getParamStringByValue(param.id, info->value, text) == kResultOk) {
        std::string formatted = StringConvert::convert(text);
        snprintf(info->text, sizeof(info->text), "%s", formatted.c_str());
    }
    return true;
}

static bool vst3_has_audio_input(plugin_instance_t* base) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance) return false;
    for (const auto& bus : instance->inputs) {
        if (bus.active) return true;
    }
    return false;
}

static bool vst3_gui_create(plugin_instance_t* base, unsigned long parent_window, uint32_t* width, uint32_t* height,
                            char* error, size_t error_size) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->controller) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }
    if (instance->gui_open) return true;

    IPlugView* view = instance->controller->createView(ViewType::kEditor);
    if (!view) {
        set_error(error, error_size, "plugin has no editor");
        return false;
    }
    instance->view = owned(view);
    instance->frame->resize_callback = instance->resize_callback;
    instance->frame->resize_data = instance->resize_data;
    instance->view->setFrame(instance->frame);
    FUnknownPtr<IPlugViewContentScaleSupport> scale_support(instance->view.get());
    if (scale_support) {
        scale_support->setContentScaleFactor(1.0f);
    }
    if (instance->view->isPlatformTypeSupported(kPlatformTypeX11EmbedWindowID) == kResultFalse) {
        fprintf(stderr, "vst3: editor does not report X11EmbedWindowID support; trying attach\n");
    }
    if (instance->view->attached(reinterpret_cast<void*>(static_cast<uintptr_t>(parent_window)),
                                 kPlatformTypeX11EmbedWindowID) != kResultOk) {
        set_error(error, error_size, "plugin editor failed to attach");
        instance->view->setFrame(nullptr);
        instance->view = nullptr;
        return false;
    }

    ViewRect rect{};
    if (instance->view->getSize(&rect) != kResultOk || rect.right <= rect.left || rect.bottom <= rect.top) {
        rect.left = 0;
        rect.top = 0;
        rect.right = 800;
        rect.bottom = 600;
    }
    ViewRect size{0, 0, rect.right - rect.left, rect.bottom - rect.top};
    instance->view->onSize(&size);
    instance->gui_rect = size;
    instance->repaint_ticks = 8;
    // Some editors ignore the initial same-size relayout and only paint after a
    // size change. Toggle the width by a pixel so the first frame appears
    // without the user having to close and reopen the editor.
    instance->redraw_ticks = 4;
    *width = static_cast<uint32_t>(size.right - size.left);
    *height = static_cast<uint32_t>(size.bottom - size.top);
    instance->gui_open = true;
    return true;
}

static void vst3_gui_destroy(plugin_instance_t* base) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->view) return;
    instance->view->removed();
    instance->view->setFrame(nullptr);
    instance->view = nullptr;
    instance->gui_open = false;
}

static void vst3_main_thread_tick(plugin_instance_t* base) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->host) return;
    if (instance->controller) {
        std::vector<PendingParam> params;
        {
            std::lock_guard<std::mutex> lock(instance->controller_param_mutex);
            params.swap(instance->controller_params);
        }
        for (const auto& param : params) {
            instance->controller->setParamNormalized(param.id, param.value);
        }
    }
    instance->host->run_loop()->service();
    if (instance->gui_open && instance->view && instance->repaint_ticks > 0) {
        instance->repaint_ticks--;
        instance->view->onSize(&instance->gui_rect);
    }
    if (instance->gui_open && instance->view && instance->redraw_ticks > 0) {
        instance->redraw_ticks--;
        ViewRect rect = instance->gui_rect;
        if ((instance->redraw_ticks % 2) == 1 && rect.right > rect.left + 1) rect.right -= 1;
        instance->view->onSize(&rect);
    }
}

static void vst3_set_gui_resize_callback(plugin_instance_t* base, plugin_gui_resize_fn callback, void* data) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance) return;
    instance->resize_callback = callback;
    instance->resize_data = data;
    if (instance->frame) {
        instance->frame->resize_callback = callback;
        instance->frame->resize_data = data;
    }
}

static void vst3_request_redraw(plugin_instance_t* base) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->view || !instance->gui_open) return;
    instance->redraw_ticks = 4;
}

static bool vst3_save_state(plugin_instance_t* base, uint8_t** data, size_t* size, char* error,
                            size_t error_size) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->component) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }

    MemoryStream component_state;
    if (instance->component->getState(&component_state) != kResultOk) {
        set_error(error, error_size, "plugin rejected component state save");
        return false;
    }

    MemoryStream controller_state;
    bool has_controller_state = false;
    if (instance->controller && !instance->single_component) {
        if (instance->controller->getState(&controller_state) == kResultOk) {
            has_controller_state = true;
        }
    }

    const uint32_t component_size = static_cast<uint32_t>(component_state.data().size());
    const uint32_t controller_size =
        has_controller_state ? static_cast<uint32_t>(controller_state.data().size()) : 0;
    const size_t total = 12 + static_cast<size_t>(component_size) + static_cast<size_t>(controller_size);
    uint8_t* buffer = static_cast<uint8_t*>(malloc(total));
    if (!buffer) {
        set_error(error, error_size, "out of memory");
        return false;
    }
    memcpy(buffer, "VST3", 4);
    memcpy(buffer + 4, &component_size, sizeof(component_size));
    memcpy(buffer + 8, &controller_size, sizeof(controller_size));
    memcpy(buffer + 12, component_state.data().data(), component_size);
    if (controller_size > 0) {
        memcpy(buffer + 12 + component_size, controller_state.data().data(), controller_size);
    }
    *data = buffer;
    *size = total;
    return true;
}

static bool vst3_load_state(plugin_instance_t* base, const uint8_t* data, size_t size, char* error,
                            size_t error_size) {
    auto* instance = reinterpret_cast<Vst3Instance*>(base);
    if (!instance || !instance->component) {
        set_error(error, error_size, "plugin is not loaded");
        return false;
    }
    if (!data || size < 12 || memcmp(data, "VST3", 4) != 0) {
        set_error(error, error_size, "invalid VST3 state");
        return false;
    }

    uint32_t component_size = 0;
    uint32_t controller_size = 0;
    memcpy(&component_size, data + 4, sizeof(component_size));
    memcpy(&controller_size, data + 8, sizeof(controller_size));
    if (static_cast<size_t>(component_size) + static_cast<size_t>(controller_size) + 12 != size) {
        set_error(error, error_size, "invalid VST3 state sizes");
        return false;
    }

    const uint8_t* component_data = data + 12;
    const uint8_t* controller_data = component_data + component_size;

    MemoryStream component_stream;
    component_stream.reset(component_data, component_size);
    if (instance->component->setState(&component_stream) != kResultOk) {
        set_error(error, error_size, "plugin rejected component state load");
        return false;
    }

    if (instance->controller && !instance->single_component) {
        MemoryStream sync_stream;
        sync_stream.reset(component_data, component_size);
        instance->controller->setComponentState(&sync_stream);
        if (controller_size > 0) {
            MemoryStream controller_stream;
            controller_stream.reset(controller_data, controller_size);
            if (instance->controller->setState(&controller_stream) != kResultOk) {
                set_error(error, error_size, "plugin rejected controller state load");
                return false;
            }
        }
    }
    return true;
}

static const plugin_format_t vst3_plugin_format = {
    "vst3",
    vst3_load,
    vst3_destroy,
    vst3_activate,
    vst3_start,
    vst3_stop,
    vst3_deactivate,
    vst3_process,
    vst3_note_on,
    vst3_note_off,
    vst3_set_param,
    vst3_has_audio_input,
    vst3_gui_create,
    vst3_gui_destroy,
    vst3_main_thread_tick,
    vst3_set_gui_resize_callback,
    vst3_request_redraw,
    vst3_param_count,
    vst3_param_info,
    vst3_save_state,
    vst3_load_state,
};

extern "C" const plugin_format_t* vst3_format(void) {
    return &vst3_plugin_format;
}
