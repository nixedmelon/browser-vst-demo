CC ?= cc
CXX ?= c++
CFLAGS ?= -O2 -g -Wall -Wextra -std=c11 -fPIC
CXXFLAGS ?= -O2 -g -Wall -Wextra -std=c++17 -fPIC
VST3_INCLUDE ?= /usr/src/vst3sdk
CPPFLAGS += -I$(CLAP_INCLUDE) -I$(VST3_INCLUDE) -Igenerated -D_POSIX_C_SOURCE=200809L -D_DEFAULT_SOURCE
LDLIBS += -lX11 -lXtst -lturbojpeg -lprotobuf-c -lm -ldl -lpthread

SRC = main.c format.c clap.c vst2.c gui.c proto.c wav.c generated/host.pb-c.c
VST3_OBJ = vst3-sdk/hosting-module.o \
           vst3-sdk/hosting-module_linux.o \
           vst3-sdk/hosting-hostclasses.o \
           vst3-sdk/hosting-connectionproxy.o \
           vst3-sdk/hosting-eventlist.o \
           vst3-sdk/hosting-parameterchanges.o \
           vst3-sdk/hosting-pluginterfacesupport.o \
           vst3-sdk/vst-vstinitiids.o \
           vst3-sdk/utility-stringconvert.o \
           vst3-sdk/common-threadchecker_linux.o \
           vst3-sdk/common-commoniids.o \
           vst3-sdk/common-commonstringconvert.o \
           vst3-sdk/base-funknown.o \
           vst3-sdk/base-ustring.o \
           vst3-sdk/base-conststringtable.o \
           vst3-sdk/base-coreiids.o
OBJ = $(SRC:.c=.o) vst3.o $(VST3_OBJ)

plugin-host: $(OBJ)
	$(CXX) $(CXXFLAGS) -o $@ $(OBJ) $(LDLIBS)

%.o: %.c
	$(CC) $(CFLAGS) $(CPPFLAGS) -c $< -o $@

vst3.o: vst3.cpp vst3.h
	$(CXX) $(CXXFLAGS) $(CPPFLAGS) -c $< -o $@

vst3-sdk:
	mkdir -p vst3-sdk

vst3-sdk/hosting-%.o: $(VST3_INCLUDE)/public.sdk/source/vst/hosting/%.cpp | vst3-sdk
	$(CXX) $(CXXFLAGS) $(CPPFLAGS) -c $< -o $@

vst3-sdk/base-%.o: $(VST3_INCLUDE)/pluginterfaces/base/%.cpp | vst3-sdk
	$(CXX) $(CXXFLAGS) $(CPPFLAGS) -c $< -o $@

vst3-sdk/vst-%.o: $(VST3_INCLUDE)/public.sdk/source/vst/%.cpp | vst3-sdk
	$(CXX) $(CXXFLAGS) $(CPPFLAGS) -c $< -o $@

vst3-sdk/utility-%.o: $(VST3_INCLUDE)/public.sdk/source/vst/utility/%.cpp | vst3-sdk
	$(CXX) $(CXXFLAGS) $(CPPFLAGS) -c $< -o $@

vst3-sdk/common-%.o: $(VST3_INCLUDE)/public.sdk/source/common/%.cpp | vst3-sdk
	$(CXX) $(CXXFLAGS) $(CPPFLAGS) -c $< -o $@

main.c proto.c: generated/host.pb-c.h

clean:
	rm -f $(OBJ) plugin-host
	rm -rf vst3-sdk

.PHONY: clean
