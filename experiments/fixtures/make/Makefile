# 24 independent CPU-bound jobs. Each job logs start/end so the experiment
# can reconstruct real concurrency.
BATON ?= baton
LOG   ?= /tmp/baton-exp.log
DUR   ?= 400ms
N     ?= 24

JOBS := $(addprefix job,$(shell seq 1 $(N)))

all: $(JOBS)

$(JOBS):
	@BATON_TOOL=make $(BATON) burn --dur $(DUR) --log $(LOG) --name make-$@

.PHONY: all $(JOBS)
