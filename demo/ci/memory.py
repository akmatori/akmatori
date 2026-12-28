"""Measures the memory of Akmatori's containers from the kernel's counters.

usage (as root, on the Docker host, cgroup v2):
  memory.py idle <seconds>          wait until every container is that old, then read once
  memory.py during <command>...     measure while the command runs, and 60 s longer

Raw values go to stderr, tables (Markdown) to stdout. Sources, per container:
  total               memory.current: everything the kernel counts for the container
  without file cache  memory.current - (file - shmem) from memory.stat. "file" also
                      holds shared memory (PostgreSQL's buffers), which is no cache.
  anon                "anon" in memory.stat: heap and stack of the processes only
  peak                memory.peak: the highest total, kept by the kernel, so no peak
                      is missed. It counts from the start of the container. For
                      "during" it is reset first (Linux 6.12 or later).
The kernel keeps no peak without file cache or for several containers together.
Those values are sampled and marked so: a shorter peak can be missed.

The stand-in sends four fixed commands and answers at once. A real LLM runs for
minutes, with more output and longer texts, and can need more memory than this.
"""
import datetime, json, os, subprocess, sys, time

AKMATORI = ["akmatori-api", "akmatori-agent", "akmatori-mcp-gateway",
            "akmatori-postgres", "akmatori-frontend", "akmatori-proxy"]
OTHERS = ["media-01", "llm-stand-in"]  # the demo server and the LLM stand-in
CGROUPS, PROC = "/sys/fs/cgroup", "/proc"
INTERVAL, AFTER = 0.01, 60  # seconds; the stand-in's investigation takes less than a second
KINDS = ["total", "without file cache", "anon"]


def say(text):
    print(text, file=sys.stderr, flush=True)


class Container:
    def __init__(self, name):
        state = json.loads(subprocess.check_output(["docker", "inspect", name]))[0]
        self.name, self.id = name, state["Id"]
        self.started = state["State"]["StartedAt"]
        with open(f"{PROC}/{state['State']['Pid']}/cgroup") as f:
            line = f.read().strip()
        if not line.startswith("0::/"):
            sys.exit(f"{name}: no cgroup v2: {line}")
        self.dir = CGROUPS + line[3:]
        self.fd = None

    def age(self):
        start = datetime.datetime.fromisoformat(self.started[:19] + "+00:00")
        return time.time() - start.timestamp()

    def read(self, file):
        with open(f"{self.dir}/{file}") as f:
            return f.read()

    def now(self):
        """[total, without file cache, anon] in bytes"""
        total = int(self.read("memory.current"))
        stat = dict(line.split() for line in self.read("memory.stat").splitlines())
        return [total, total - int(stat["file"]) + int(stat["shmem"]), int(stat["anon"])]

    def peak(self):
        return int(self.read("memory.peak"))

    def reset_peak(self):
        """A write resets memory.peak for later reads of the same open file only."""
        try:
            self.fd = os.open(f"{self.dir}/memory.peak", os.O_RDWR)
            os.write(self.fd, b"reset\n")
        except OSError as error:
            say(f"{self.name}: memory.peak cannot be reset: {error}")
            self.fd = None

    def peak_since_reset(self):
        return int(os.pread(self.fd, 64, 0))

    def raw(self):
        keys = ("anon ", "file ", "shmem ", "file_mapped ", "kernel ", "sock ", "swapcached ")
        stat = [line for line in self.read("memory.stat").splitlines() if line.startswith(keys)]
        say(f"{self.name}: {self.age():.0f} s old, {self.dir}\n"
            f"  memory.current {int(self.read('memory.current'))}  memory.peak {self.peak()}"
            f"  memory.max {self.read('memory.max').strip()}"
            f"  memory.swap.current {self.read('memory.swap.current').strip()}\n"
            f"  memory.stat: {', '.join(stat)}")


def mib(value):
    return value if isinstance(value, str) else f"{value / 2**20:.1f}"


def table(title, head, rows):
    print(f"\n**{title}** (MiB)\n\n| Container | {' | '.join(head)} |")
    print("|---" + "|---:" * len(head) + "|")
    for name, *values in rows:
        print(f"| {name} | {' | '.join(mib(v) for v in values)} |")
    sys.stdout.flush()


def total_row(name, rows):
    return [name] + [sum(column) for column in list(zip(*rows))[1:]]


def idle(seconds):
    containers = [Container(name) for name in AKMATORI]
    say(f"kernel {os.uname().release}, {os.cpu_count()} CPUs")
    time.sleep(max(0, seconds - min(c.age() for c in containers)))
    rows = [[c.name, *c.now(), c.peak()] for c in containers]
    for c in containers:
        c.raw()
    table(f"Idle: read once, {min(c.age() for c in containers):.0f} s after the start, no work so far",
          KINDS + ["peak since the start"], rows + [total_row("**Sum**", rows)])


def during(command):
    containers = [Container(name) for name in AKMATORI]
    before = [c.peak() for c in containers]
    for c in containers:
        c.reset_peak()
    can_reset = all(c.fd is not None for c in containers)

    highest = [[0, 0, 0] for _ in containers]
    highest_sum, samples, gap, last = [0, 0, 0], 0, 0, time.monotonic()
    began, ended = last, None
    process = subprocess.Popen(command, stdout=sys.stderr)
    while ended is None or time.monotonic() - ended < AFTER:
        if ended is None and process.poll() is not None:
            ended = time.monotonic()
        values = [c.now() for c in containers]
        highest = [list(map(max, old, new)) for old, new in zip(highest, values)]
        highest_sum = list(map(max, highest_sum, map(sum, zip(*values))))
        samples, gap, last = samples + 1, max(gap, time.monotonic() - last), time.monotonic()
        time.sleep(INTERVAL)

    after = [c.peak() for c in containers]
    if can_reset:
        peaks = [c.peak_since_reset() for c in containers]
    else:  # an old peak hides a lower new one: take the highest sample instead
        peaks = [new if new > old else high[0] for old, new, high in zip(before, after, highest)]
    say(f"command: exit code {process.returncode} after {ended - began:.0f} s, then {AFTER} s more")
    say(f"{samples} samples, longest gap {gap:.3f} s")
    for c in containers:
        c.raw()
        new = Container(c.name)
        if (new.id, new.started) != (c.id, c.started):
            sys.exit(f"{c.name} was started again: its values are not usable")
    if process.returncode:
        sys.exit(f"the command failed: {process.returncode}")

    rows = [[c.name, old, peak, high[1], high[2]]
            for c, old, peak, high in zip(containers, before, peaks, highest)]
    source = "kernel, reset before" if can_reset else "kernel if above the peak before, else sampled"
    table("One investigation: highest values",
          ["peak before it (kernel)", f"peak total ({source})",
           "without file cache (sampled)", "anon (sampled)"],
          rows + [total_row("**Sum of the rows**", rows),
                  ["**Highest sum at one moment (sampled)**", "", *highest_sum]])
    rows = [[c.name, *c.now(), c.peak()] for c in map(Container, OTHERS)]
    table("Not in the sums: demo server and LLM stand-in, after the investigation",
          KINDS + ["peak since the start"], rows)


if __name__ == "__main__":
    if sys.argv[1:2] == ["idle"] and len(sys.argv) == 3:
        idle(int(sys.argv[2]))
    elif sys.argv[1:2] == ["during"] and len(sys.argv) > 2:
        during(sys.argv[2:])
    else:
        sys.exit(__doc__)
