#!/usr/bin/env python3
"""Exercise a freshly built Termdesk through isolated Unix sockets and PTYs.

Never reads, lists, attaches to, or signals the user's real Termdesk sessions.
All configuration, trust records, logs, buffers and sockets live in a temporary
root. Only processes launched by this script are terminated during cleanup.
"""
import base64
import fcntl
import json
import shutil
import os
from pathlib import Path
import pty
import re
import select
import signal
import socket
import struct
import subprocess
import tempfile
import termios
import threading
import time
from types import SimpleNamespace

REPO = Path(__file__).resolve().parents[1]


def wait_for(check, description, timeout=4):
    end = time.monotonic() + timeout
    while time.monotonic() < end:
        if check():
            return
        time.sleep(0.025)
    raise AssertionError(description)


def isolated_env(root, **config):
    """The environment of a user whose home is root, with these settings."""
    env = os.environ.copy()
    env.update(HOME=str(root), XDG_CONFIG_HOME=str(root / 'config'),
               XDG_CACHE_HOME=str(root / 'cache'),
               XDG_RUNTIME_DIR=str(root), TERMDESK_HOME=str(root),
               TERMDESK_CONFIG_PATH=str(root / 'config.toml'),
               TERMDESK_LOG_LEVEL='off', TERMDESK_GRAPHICS='kitty',
               SHELL='/bin/bash', TERM='xterm-256color')
    for name in ('TERMDESK', 'TERMDESK_DEBUG', 'TERMDESK_PROJECT_DIR', 'TERMDESK_CLIENT_ENV'):
        env.pop(name, None)
    options = {'tour_completed': True, 'animations': False,
               'enabled_widgets': 'clock'}
    options.update(config)
    (root / 'config.toml').write_text(''.join(
        f'{key} = {json.dumps(value)}\n' for key, value in options.items()))
    return env


class Session:
    def __init__(self, binary, root, name, cwd, project_dir=None, **config):
        self.root, self.binary, self.name = root, binary, name
        self.env = isolated_env(root, **config)
        if project_dir is not None:
            self.env['TERMDESK_PROJECT_DIR'] = str(project_dir)
        self.server = subprocess.Popen([binary, '--server', name], cwd=cwd,
            env=self.env, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE, start_new_session=True)
        self.path = root / 'termdesk' / f'{name}.sock'
        wait_for(lambda: self.path.exists(), 'isolated server did not start')
        self.conn = socket.socket(socket.AF_UNIX)
        self.conn.connect(str(self.path))
        self.closed = False
        self.pending = b''
        self.send('R', struct.pack('>HH', 30, 100))
        self.drain(0.5)

    def send(self, typ, payload):
        self.conn.sendall(typ.encode() + struct.pack('>I', len(payload)) + payload)

    def keys(self, payload):
        self.send('I', payload)

    def drain(self, duration=0.15):
        end = time.monotonic() + duration
        output = b''
        while time.monotonic() < end:
            if select.select([self.conn], [], [], min(0.03, max(0, end-time.monotonic())))[0]:
                data = self.conn.recv(1 << 20)
                if not data:
                    self.closed = True
                    break
                self.pending += data
                while len(self.pending) >= 5:
                    length = struct.unpack('>I', self.pending[1:5])[0]
                    if len(self.pending) < 5 + length:
                        break
                    typ = self.pending[:1]
                    if typ in (b'O', b'S'):
                        output += self.pending[5:5+length]
                    self.pending = self.pending[5+length:]
        return output

    def command(self, command):
        self.keys(b'\x15' + command.encode() + b'\r')
        return self.drain(0.25)

    def open_shell(self):
        self.keys(b'\x0e')
        self.drain(0.3)
        marker = self.root / 'shell-ready'
        self.command(f"printf ready > '{marker}'")
        wait_for(marker.exists, 'shell did not accept input')

    def cli(self, *args):
        return subprocess.run([self.binary, *args], env=self.env, cwd=self.root,
                              capture_output=True, timeout=4, check=True)

    def detach(self):
        self.keys(b'\x01d')
        wait_for(lambda: bool(self.drain(0.05)) or self.closed,
                 'detach did not produce output')
        wait_for(lambda: (self.drain(0.05), self.closed)[1], 'client did not detach')
        assert self.server.poll() is None, 'detach ended the server'

    def close(self):
        self.conn.close()
        if self.server.poll() is None:
            self.server.terminate()
        try:
            self.server.wait(timeout=4)
        except subprocess.TimeoutExpired:
            self.server.kill()
            self.server.wait()
            raise AssertionError('isolated server did not stop cleanly')
        self.server.stderr.close()


def check_attach_without_terminal_reply(session):
    # pty.fork creates a new controlling terminal; /dev/tty is never the caller's.
    pid, fd = pty.fork()
    if pid == 0:
        os.chdir(session.root)
        os.execve(session.binary, [session.binary, 'attach', session.name], session.env)
    try:
        response = b''
        end = time.monotonic() + 2
        while time.monotonic() < end:
            if select.select([fd], [], [], 0.05)[0]:
                response += os.read(fd, 65536)
                if len(response) > 100:
                    break
        assert b'2026$p' in response and len(response) > 100, 'attach blocked on unanswered probe'
        os.write(fd, b'\x01d')
        deadline = time.monotonic() + 3
        while time.monotonic() < deadline:
            if select.select([fd], [], [], 0.05)[0]:
                try:
                    os.read(fd, 65536)
                except OSError:
                    break
            waited, _ = os.waitpid(pid, os.WNOHANG)
            if waited:
                pid = None
                break
        while pid and time.monotonic() < deadline:
            waited, _ = os.waitpid(pid, os.WNOHANG)
            if waited:
                pid = None
                break
            time.sleep(0.01)
        assert pid is None, 'attached client did not detach cleanly'
    finally:
        if pid:
            os.kill(pid, signal.SIGTERM)
            os.waitpid(pid, 0)
        os.close(fd)


MODE_SEQUENCE = re.compile(
    rb'\x1b\[\?(?P<modes>[\d;]+)(?P<set>[hl])'
    rb'|\x1b\[>4(?:;(?P<other_keys>\d+))?m'
    rb'|\x1b\[(?P<kitty>[<=>])(?P<flags>\d*)[\d;]*u'
    rb'|\x1b\[(?P<style>\d*) q'
    rb'|\x1b\](?:12;(?P<color>[^\x07\x1b]*)|112)(?:\x07|\x1b\\)')


def terminal_modes(output):
    """The modes a fresh terminal is in after it has received output."""
    on, other_keys, style, color = {7, 25}, 0, 0, None  # auto-wrap, visible cursor
    kitty = {'main': [], 'alt': []}  # each screen has its own stack of flags
    for m in MODE_SEQUENCE.finditer(output):
        if m['modes']:
            for mode in map(int, m['modes'].split(b';')):
                (on.add if m['set'] == b'h' else on.discard)(mode)
        elif m['kitty']:
            stack, flags = kitty['alt' if 1049 in on else 'main'], int(m['flags'] or 0)
            if m['kitty'] == b'<':
                del stack[-(flags or 1):]
            else:
                if m['kitty'] == b'=':
                    del stack[-1:]
                if m['kitty'] == b'>' or flags:
                    stack.append(flags)
        elif m['style'] is not None:
            style = int(m['style'] or 0)
        elif m[0].startswith(b'\x1b]'):
            color = m['color']
        else:
            other_keys = int(m['other_keys'] or 0)
    return {'modes': sorted(on), 'kitty keyboard': kitty, 'modifyOtherKeys': other_keys,
            'cursor style': style, 'cursor color': color}


# The questions of a client that starts, and what a terminal that can do everything answers.
ANSWERS = {b'\x1b[6n': b'\x1b[1;3R', b'\x1b_Ga=q': b'\x1b_Gi=31415926;OK\x1b\\',
           b'\x1b[c': b'\x1b[?62;4c', b'\x1b[?2026$p': b'\x1b[?2026;2$y'}


class Client:
    """A real client on its own controlling PTY. The terminal answers these questions, by
    default only the one for mode 2026."""
    def __init__(self, session, *args, answers={b'\x1b[?2026$p': b'\x1b[?2026;2$y'}):
        self.output, self.status, self.answers = b'', None, answers
        self.pid, self.fd = pty.fork()
        if self.pid == 0:
            os.chdir(session.root)
            fcntl.ioctl(0, termios.TIOCSWINSZ, struct.pack('HHHH', 30, 100, 0, 0))
            os.execve(session.binary, [session.binary, *args], session.env)

    def drain(self, duration=0.05):
        end = time.monotonic() + duration
        while time.monotonic() < end:
            if select.select([self.fd], [], [], max(0, end-time.monotonic()))[0]:
                try:
                    data = os.read(self.fd, 65536)
                except OSError:  # the client has closed its terminal
                    return
                self.output += data
                for question, answer in self.answers.items():
                    if question in data:
                        os.write(self.fd, answer)

    def wait_drawn(self):
        wait_for(lambda: (self.drain(), b'File' in self.output)[1], 'no menu bar', timeout=20)

    def ended(self):
        self.drain()
        if self.status is None:
            pid, status = os.waitpid(self.pid, os.WNOHANG)
            if pid:
                self.status = os.waitstatus_to_exitcode(status)
                self.drain()
        return self.status is not None

    def wait_clean_exit(self, description, message):
        wait_for(self.ended, f'client did not exit after {description}', timeout=20)
        assert self.status == 0, f'client failed after {description}: {self.output[-200:]}'
        assert message in self.output, f'wrong message after {description}: {self.output[-90:]}'
        left, fresh = terminal_modes(self.output), terminal_modes(b'')
        assert left == fresh, f'modes left on after {description}:\n {left}\n {fresh}'

    def close(self):
        if not self.ended():
            os.kill(self.pid, signal.SIGKILL)
            os.waitpid(self.pid, 0)
        os.close(self.fd)


def check_clients(session):
    """Every client gets the modes the app uses, gives all of them back and
    knows whether its session lives on."""
    clients = []

    def client(*args):
        clients.append(Client(session, *args))
        return clients[-1]

    try:
        first = client('new', 'modes')
        first.wait_drawn()
        os.write(first.fd, b'\x0e')  # a terminal shows the text cursor
        wait_for(lambda: (first.drain(), 25 in terminal_modes(first.output)['modes'])[1],
                 'no text cursor in terminal', timeout=20)
        first.drain(0.5)
        modes = terminal_modes(first.output)
        os.write(first.fd, b'\x01d')
        first.wait_clean_exit('a detach', b'still running')

        def attach(description):
            again = client('attach', 'modes')
            again.wait_drawn()
            again.drain(0.5)
            got = terminal_modes(again.output)
            assert got == modes, f'{description} differs from the first attach:\n {got}\n {modes}'
            return again

        second = attach('reattached terminal')
        third = attach('replacing terminal')
        second.wait_clean_exit('being replaced', b'still running')
        os.kill(third.pid, signal.SIGTERM)
        third.wait_clean_exit('SIGTERM', b'still running')
        fourth = attach('terminal after SIGTERM')
        os.kill(fourth.pid, signal.SIGHUP)
        fourth.wait_clean_exit('SIGHUP', b'still running')

        last = attach('terminal after SIGHUP')
        os.write(last.fd, b'\x01\x11')
        last.drain(0.3)
        os.write(last.fd, b'\r')
        last.wait_clean_exit('quitting', b'ended')

        refused = subprocess.run([session.binary, 'new', 'n' * 120], env=session.env, cwd=session.root,
                                 stdin=subprocess.DEVNULL, capture_output=True, timeout=20)
        assert refused.returncode == 1 and b'too long' in refused.stderr, refused

        doomed = client('new', 'modes')
        doomed.wait_drawn()
        os.kill(int((session.root / 'termdesk' / 'modes.pid').read_text()), signal.SIGKILL)
        doomed.wait_clean_exit('a hard kill of the session', b'ended')
    finally:
        for c in clients:
            c.close()
        subprocess.run([session.binary, 'kill', 'modes'], env=session.env, cwd=session.root,
                       capture_output=True, timeout=20)


def check_typing_at_start(home, binary, answered):
    """What the user types or pastes while a client starts gets to the program in the session,
    once and in order, although the client asks its terminal several questions meanwhile."""
    home.mkdir()
    session = SimpleNamespace(binary=binary, root=home, env=isolated_env(home))
    for name in list(session.env):  # with these it knows some answers already
        if name.startswith(('TERMDESK_GRAPHICS', 'TERMDESK_SIXEL', 'TERM_PROGRAM', 'KITTY_', 'WEZTERM_', 'KONSOLE_')):
            del session.env[name]
    path = home / 'typed'

    def start(kind, first, questions, leave, message):
        path.unlink(missing_ok=True)
        client = Client(session, answers={
            question: b'Rc$y\\' + (answer if answered else b'') + b'+' for question, answer in ANSWERS.items()})
        try:
            os.write(client.fd, first + b"echo '")
            client.wait_drawn()
            os.write(client.fd, b"' > typed\r")
            wait_for(lambda: (client.drain(), path.exists() and path.read_text())[1],
                     f'{kind}: the command did not arrive', timeout=20)
            asked = [question for question in ANSWERS if question in client.output]
            assert asked == questions, f'{kind}: the client has asked {asked}'
            got, want = path.read_text(), 'Rc$y\\+' * len(asked) + '\n'
            assert got == want, f'{kind}: {got!r} has arrived, not {want!r}'
            for keys in leave:
                os.write(client.fd, keys)
                client.drain(0.3)
            client.wait_clean_exit(f'{kind} was left', message)
        finally:
            client.close()

    def paste(leave, message):
        """The lines of a paste are not commands before the user presses Enter."""
        path.unlink(missing_ok=True)
        client = Client(session, answers=ANSWERS if answered else {})
        try:
            wait_for(lambda: (client.drain(0.001), b'\x1b[?2004h' in client.output)[1], 'pastes are not marked')
            os.write(client.fd, b'\x1b[200~echo one >> typed\recho two >> typed\r\x1b[201~')
            client.wait_drawn()
            client.drain(1)
            assert not path.exists(), 'the lines of an early paste are executed'
            os.write(client.fd, b'\r')
            wait_for(lambda: (client.drain(), path.exists() and path.read_text() == 'one\ntwo\n')[1],
                     'an early paste did not arrive', timeout=20)
            for keys in leave:
                os.write(client.fd, keys)
                client.drain(0.3)
            client.wait_clean_exit('a paste', message)
        finally:
            client.close()

    detach, quit = ([b'\x01d'], b'still running'), ([b'\x01\x11', b'\r'], b'ended')
    try:
        start('new session', b'\x0e', list(ANSWERS), *detach)  # opens a window
        start('existing session', b'', [b'\x1b[6n', b'\x1b[?2026$p'], *quit)
        start('restored window', b'', list(ANSWERS), *quit)
        (home / '.bashrc').write_text('sleep 0.3\n')  # as slow as with plugins
        paste(*detach)  # into a restored window
        paste(*quit)
    finally:
        subprocess.run([binary, 'kill', 'default'], env=session.env, cwd=home, capture_output=True, timeout=20)


ESCAPE_SEQUENCE = re.compile(rb'\x1b(?:\[[0-?]*[ -/]*[@-~]|[\]P_][^\x07\x1b]*(?:\x07|\x1b\\)|[ -/]*[0-~])')


def exe(pid):
    return os.readlink(f'/proc/{pid}/exe')


def children(pid):
    """The process IDs of the children of a process, with their states."""
    found = {}
    for stat in Path('/proc').glob('[0-9]*/stat'):
        try:
            state, parent = stat.read_text().rsplit(')', 1)[1].split()[:2]
        except OSError:  # it has ended meanwhile
            continue
        if int(parent) == pid:
            found[int(stat.parent.name)] = state
    return found


class Desktop:
    """A session with a real client, to replace the build that it runs."""
    def __init__(self, binary, root):
        root.mkdir()
        self.binary, self.root = str(binary), root
        self.env = isolated_env(root)
        self.client = Client(self, 'new', 'desk')
        self.client.wait_drawn()
        self.server = int((root / 'termdesk' / 'desk.pid').read_text())
        self.app, = children(self.server)
        self.seen = 0
        self.windows = []  # in the order of the dock

    def wait(self, check, description):
        def ready():
            self.client.drain(0.02)
            assert self.client.status is None and not self.client.ended(), \
                f'client has ended: {self.client.output[-200:]}'
            return check()
        wait_for(ready, description, timeout=20)

    def keys(self, keys, pause=0.3):
        os.write(self.client.fd, keys)
        self.client.drain(pause)

    def screen(self):
        """What has been drawn since the last look(), without blanks: they may be skipped."""
        return ESCAPE_SEQUENCE.sub(b'', self.client.output[self.seen:]).replace(b' ', b'')

    def look(self):
        self.seen = len(self.client.output)

    def file(self, name):
        path = self.root / name
        self.wait(lambda: path.exists() and path.read_text().endswith('\n'), f'{name} was not written')
        return path.read_text().strip()

    def open_window(self, name, command):
        self.keys(b'\x01n', 0.5)
        self.keys(f'cd {self.root}; {command}\r'.encode(), 0.5)
        self.windows.append(name)

    def focus(self, name):
        self.keys(b'\x01%d' % (self.windows.index(name) + 1))

    def run(self, binary, *args):
        """Run a command of termdesk while the client goes on."""
        process = subprocess.Popen([str(binary), *args], env=self.env, cwd=self.root, text=True,
                                   stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
        while process.poll() is None:
            self.client.drain(0.02)
        return process.returncode, process.stdout.read() + process.stderr.read()

    def menu_restart(self):
        self.keys(b'\x01\x1b')  # Normal mode
        self.keys(b'f')
        self.keys(b'\x1b[B' * 5)
        self.look()
        self.keys(b'\r', 0)

    def close(self):
        self.client.close()
        if Path(f'/proc/{self.server}').exists():
            os.kill(self.server, signal.SIGTERM)
        wait_for(lambda: not Path(f'/proc/{self.server}').exists(), 'the session does not end', timeout=20)


FULL_SCREEN = """
import os, tty
tty.setraw(0)
print(os.getpid(), file=open('full-screen.pid', 'w'))
os.write(1, b'\\x1b[?1049h\\x1b[?1000h\\x1b[?1006h\\x1b[?2004h\\x1b[?25l\\x1b[2J\\x1b[5;9Hdrawn-once')
with open('full-screen.input', 'ab', 0) as log:
    while True:
        log.write(os.read(0, 1000))
"""

# Prints as fast as it can until the app has been replaced, and 2000 lines more.
COUNTER = """
import os
app = f'/proc/{os.getppid()}/cmdline'
before, n, left = open(app).read(), 0, 2000
print('started', file=open('counter.started', 'w'))
while left:
    n += 1
    print(f'line {n:08}')
    if left < 2000 or n % 100 == 0 and open(app).read() not in ('', before):
        left -= 1
print(n, file=open('counter.last', 'w'))
input()
"""

# Ends as soon as the app has been replaced, before the new one can know it.
ENDS_AFTER_EXEC = """
import os
app = f'/proc/{os.getppid()}/cmdline'
before = open(app).read()
print('started', file=open('after.started', 'w'))
while open(app).read() in ('', before):
    pass
"""

# Ends while the app is paused: that saves the second state, after the server.
ENDS_WHILE_PAUSED = """
import glob
states = set()
print('started', file=open('paused.started', 'w'))
while len(states) < 2:
    states.update(glob.glob('termdesk/restart-*'))
"""


def check_restart(root, first, second, incompatible):
    """Programs go on while the build is replaced: by a command, by one that is
    typed in the session, and by the menu."""
    d = Desktop(first, root / 'restart')
    try:
        for name, text in {'full-screen': FULL_SCREEN, 'counter': COUNTER,
                           'after': ENDS_AFTER_EXEC, 'paused': ENDS_WHILE_PAUSED}.items():
            (d.root / f'{name}.py').write_text(text)
        d.open_window('shell', 'x=kept; echo $$ > shell.pid')
        editor = shutil.which('nvim')
        if editor:
            d.open_window('editor', f'echo $$ > editor.pid; exec {editor} --clean document')
            d.keys(b'iunsaved-text')
        else:
            print('SKIP: Neovim during a restart (nvim unavailable)', flush=True)
            d.open_window('editor', 'echo $$ > editor.pid')
        d.open_window('full-screen', 'exec python3 full-screen.py')
        programs = {name: int(d.file(f'{name}.pid')) for name in ('shell', 'editor', 'full-screen')}
        for name in ('after', 'paused', 'counter'):
            d.open_window(name, f'exec python3 {name}.py')
            d.file(f'{name}.started')

        def check_programs(build):
            for name, pid in (('server', d.server), ('app', d.app), ('client', d.client.pid)):
                d.wait(lambda: exe(pid) == str(build), f'the {name} runs {exe(pid)}, not {build}')
            assert int((d.root / 'termdesk' / 'desk.pid').read_text()) == d.server
            now = children(d.app)
            for name, pid in programs.items():
                assert now.get(pid, 'Z') != 'Z', f'{name} has ended'
            d.focus('shell')
            d.keys(b'echo $x $$ > shell.after\r')
            assert d.file('shell.after') == f'kept {programs["shell"]}', 'the shell is another one'
            (d.root / 'shell.after').unlink()
            d.look()
            d.focus('full-screen')
            d.keys(b'\x01k')
            d.wait(lambda: b'drawn-once' in d.screen(), 'the screen of a program is lost')
            log = d.root / 'full-screen.input'
            log.write_bytes(b'')
            d.keys(b'k\x1b[200~pasted\x1b[201~\x1b[<0;50;15M\x1b[<0;50;15m')
            d.wait(lambda: log.read_bytes().endswith(b'm'), 'no input after the restart')
            got = log.read_bytes()
            assert re.fullmatch(rb'k\x1b\[200~pasted\x1b\[201~\x1b\[<0;\d+;\d+M\x1b\[<0;\d+;\d+m', got), \
                f'the modes of a program are lost, it gets {got}'
            d.keys(b'\x01j')

        def check_restarted(build):
            d.wait(lambda: b'File' in d.screen(), 'the client shows nothing after the restart')
            check_programs(build)

        def held():
            """What the server and the app hold: open files, and processes to wait for."""
            files = [re.sub(r'\d+', 'N', os.readlink(fd)) for pid in (d.server, d.app)
                     for fd in Path(f'/proc/{pid}/fd').iterdir()]
            return sorted(files), children(d.server).keys(), children(d.app).keys()

        d.look()
        code, said = d.run(second, 'restart', 'desk')
        assert (code, said) == (0, 'Restarted session "desk"\n'), f'{code} {said}'
        check_restarted(second)

        # Copy the history of the counter, which goes back to the time before the
        # switch: about 5000 lines fit into the buffer of the terminal meanwhile.
        last = int(d.file('counter.last'))
        d.focus('counter')
        d.look()
        d.keys(b'\x01cggvGy')
        copied = re.compile(rb'\x1b\]52;c;([^\x07\x1b]+)[\x07\x1b]')
        d.wait(lambda: copied.search(d.client.output, d.seen), 'nothing is copied')
        text = base64.b64decode(copied.search(d.client.output, d.seen)[1])
        lines = [int(line) for line in re.findall(rb'line (\d{8})', text)]
        assert len(lines) > 9000, f'only {len(lines)} lines are left'
        assert lines == list(range(last - len(lines) + 1, last + 1)), 'lines are lost, doubled or mixed up'

        d.look()
        d.keys(b'\r')
        for name in ('counter', 'after', 'paused'):
            d.focus(name)
            d.wait(lambda: b'[exited]' in d.screen(), f'nobody sees that {name} has ended')
            d.look()
            d.keys(b'q')
            d.windows.remove(name)
        before = held()
        assert before[1:] == ({d.app}, set(programs.values())), f'processes are left: {before}'

        d.focus('shell')
        d.look()
        d.keys(f"'{first}' restart > typed; echo $? >> typed\r".encode(), 0)
        assert d.file('typed') == 'Restarted session "desk"\n0'
        check_restarted(first)

        # Refusals leave everything as it is, and give the reason.
        code, said = d.run(incompatible, 'restart', 'desk')
        assert code == 1 and 'this build reads version' in said, f'{code} {said}'
        away = Path(f'{first}.away')
        Path(first).rename(away)
        d.menu_restart()
        d.wait(lambda: b'RestartFailed' in d.screen() and b'nosuch' in d.screen(), 'the menu does not say why it failed')
        away.rename(first)
        check_programs(first)

        # An update puts another file in this place.
        update = Path(f'{first}.update')
        shutil.copy2(second, update)
        update.replace(first)
        assert exe(d.app) == f'{first} (deleted)'
        d.menu_restart()
        check_restarted(first)
        assert held() == before, f'something is left over:\n {held()}\n {before}'

        if editor:
            d.focus('editor')
            d.keys(b'-and-more\x1b:w\r')
            d.wait((d.root / 'document').exists, 'the editor does not save')
            assert (d.root / 'document').read_text() == 'unsaved-text-and-more\n'
    finally:
        d.close()


# Notes what it gets.
INPUT_LOG = """
import os, tty
tty.setraw(0)
os.write(1, b'\\x1b[?2004h')
print('started', file=open('log.started', 'w'))
with open('log.input', 'ab', 0) as log:
    while True:
        log.write(os.read(0, 65536))
"""


def check_strange_paste(root, binary):
    """A paste ends at its mark, whatever it contains, and what is typed next is typed."""
    root.mkdir()
    s = Session(binary, root, 'paste', root)
    try:
        s.open_shell()
        (root / 'log.py').write_text(INPUT_LOG)
        s.command('exec python3 log.py')
        wait_for((root / 'log.started').exists, 'the program does not start')
        log = root / 'log.input'
        for part in b'a\x1b[200~\x1b[31mone\x1b]0;', b'two\r\x90three\x1b[201~b':
            s.keys(part)
            s.drain(0.1)
        wait_for(lambda: log.read_bytes().endswith(b'b'), 'what is typed after a paste does not arrive')
        got = log.read_bytes()  # termdesk leaves out ESC, which could end the paste
        assert got == b'a\x1b[200~[31mone]0;two\rthree\x1b[201~b', f'the program gets {got}'
        s.keys(b'\x9bM!!!')  # Bubble Tea does not expect this form of an old mouse report
        s.drain(0.1)
        s.keys(b'c')
        wait_for(lambda: log.read_bytes().endswith(b'c'), 'a mouse report ends the session')
    finally:
        s.close()


def check_input_during_restart(root, first, second):
    """What the user types and pastes meanwhile arrives once, in order, and pasted
    text does not become keys."""
    d = Desktop(first, root / 'input')
    typed, stop = bytearray(), threading.Event()

    def type_along():
        n = 0
        while not stop.is_set():
            n += 1
            pieces = [b'%d' % int(digit) for digit in str(n)] + [b'.']
            if n % 15 == 0:
                text = b''.join(b'line %d of paste %d\r' % (line, n) for line in range(200))
                paste = b'\x1b[200~' + text + b'\x1b[201~'
                pieces = [paste[i:i+100] for i in range(0, len(paste), 100)]
            for piece in pieces:
                os.write(d.client.fd, piece)
                typed.extend(piece)
                time.sleep(0.001)

    user = threading.Thread(target=type_along)
    try:
        for i in range(4):  # a full history makes the switch take longer
            d.open_window(f'full {i}', f'seq 12000; echo done > full{i}')
            d.file(f'full{i}')
        (d.root / 'log.py').write_text(INPUT_LOG)
        d.open_window('log', 'exec python3 log.py')
        d.file('log.started')
        user.start()
        for build in (second, first) * 4:
            code, said = d.run(build, 'restart', 'desk')
            assert (code, said) == (0, 'Restarted session "desk"\n'), f'{code} {said}'
            d.client.drain(0.2)
        stop.set()
        while user.is_alive():
            d.client.drain(0.02)
        log = d.root / 'log.input'
        d.keys(b'the end')
        typed.extend(b'the end')
        d.wait(lambda: log.read_bytes().endswith(b'the end'), 'the last keys do not arrive')
        got = log.read_bytes()
        same = len(os.path.commonprefix([got, bytes(typed)]))
        assert got == typed, f'{len(typed)} bytes typed, {len(got)} arrived; after {same} of them ' \
            f'{bytes(typed[same:same+60])} became {got[same:same+60]}'
    finally:
        stop.set()
        d.close()


def check_restart_of_old_session(root, old, new):
    """The session of a build that knows no restart is left alone."""
    d = Desktop(old, root / 'old')
    try:
        code, said = d.run(new, 'restart', 'desk')
        assert code == 1 and 'cannot restart in place; its programs keep running' in said, f'{code} {said}'
        d.open_window('shell', 'echo works > shell')
        assert d.file('shell') == 'works' and exe(d.app) == str(old)
    finally:
        d.close()


# The last commit without restart in place.
OLD_COMMIT = 'd2cdf56'


def build_old(root):
    """Build the old commit, or return None if that is not possible here."""
    source, binary = root / 'old-source', root / 'td-old'
    source.mkdir()
    archive = subprocess.run(['git', 'archive', OLD_COMMIT], cwd=REPO, capture_output=True)
    if archive.returncode or subprocess.run(['tar', '-x'], cwd=source, input=archive.stdout).returncode \
            or subprocess.run(['go', 'build', '-o', binary, './cmd/termdesk'], cwd=source).returncode:
        return None
    return binary


def build_incompatible(root):
    """Build a termdesk that uses another format for the state of a session."""
    binary, changed, overlay = root / 'td-incompatible', root / 'handover.go', root / 'overlay.json'
    source = REPO / 'internal' / 'handover' / 'handover.go'
    text = source.read_text()
    changed.write_text(re.sub(r'const Version = \d+', 'const Version = 1000', text))
    assert changed.read_text() != text
    overlay.write_text(json.dumps({'Replace': {str(source): str(changed)}}))
    subprocess.run(['go', 'build', '-overlay', overlay, '-o', binary, './cmd/termdesk'], cwd=REPO, check=True)
    return binary


def main():
    results = []
    with tempfile.TemporaryDirectory(prefix='td-e2e-', dir='/tmp') as temp:
        root = Path(temp)
        binary = str(root / 'td-bin')
        subprocess.run(['go', 'build', '-o', binary, './cmd/termdesk'], cwd=REPO, check=True)
        live = root / 'live'; live.mkdir()
        s = Session(binary, live, 'review', live)
        try:
            s.open_shell()
            for _ in range(3):
                assert 'review' in s.cli('ls').stdout.decode()
                s.drain()
                assert not s.closed, 'listing disconnected active client'
            results.append('listing preserves attached client')

            marker = live / 'paste-executed'
            s.keys(b'\x1b[200~' + f"printf executed > '{marker}'\n".encode() + b'\x1b[201~')
            s.drain(0.3)
            assert not marker.exists(), 'paste executed before Enter'
            s.keys(b'\r'); s.drain(0.2)
            wait_for(marker.exists, 'protected paste did not execute after Enter')
            results.append('multiline paste waits for Enter')

            # Terminal output must neither read nor delete this ordinary file.
            victim = live / 'ordinary-file'; victim.write_text('keep this marker')
            encoded = base64.b64encode(str(victim).encode()).decode()
            s.command(f"printf '\\033_Ga=T,t=t,f=100,i=456;{encoded}\\033\\134'")
            assert victim.read_text() == 'keep this marker'
            results.append('graphics output cannot delete local files')

            # Direct transmission still travels through the real app/server path.
            direct = s.command("printf '\\033_Ga=t,i=42,f=100;AAAA\\033\\134\\033_Ga=p,i=42,c=1,r=1\\033\\134'")
            assert b'\x1b_Ga=t,i=' in direct and b'\x1b_Ga=p,i=' in direct, 'direct graphics lost'
            results.append('direct graphics transmit/place remains functional')

            # Negotiated filesystem rejection falls back to direct; the DA1
            # sentinel must arrive after both graphics replies.
            query_script = live / 'graphics-query.py'
            reply_file = live / 'graphics-reply'
            query_script.write_text("import os,tty,termios\n"
                "old=termios.tcgetattr(0);tty.setraw(0)\n"
                "os.write(1,b'\\x1b_Ga=q,t=f,i=7;\\x1b\\\\\\x1b_Ga=q,t=d,i=8,s=1,v=1;AAAA\\x1b\\\\\\x1b[c')\n"
                "data=b''\n"
                "while not data.endswith(b'c'): data+=os.read(0,4096)\n"
                "termios.tcsetattr(0,termios.TCSANOW,old)\n"
                "open(" + repr(str(reply_file)) + ", 'wb').write(data)\n")
            s.command(f"python3 '{query_script}'")
            wait_for(reply_file.exists, 'graphics query negotiation did not complete')
            reply = reply_file.read_bytes()
            assert b'i=7;ENOTSUPPORTED' in reply and b'i=8;OK' in reply
            assert reply.index(b'i=7;') < reply.index(b'i=8;') < reply.index(b'\x1b[')
            results.append('graphics negotiation replies precede DA1 sentinel')

            # Split, type into the new pane, then return to a single pane.
            s.keys(b'\x01%'); s.drain(0.25)
            split_marker = live / 'split-input'
            s.command(f"printf split > '{split_marker}'")
            wait_for(split_marker.exists, 'new split did not receive input')
            s.keys(b'\x01x'); s.drain(0.2)
            results.append('split input and close work through PTY')

            # Save this project workspace despite there being no project config.
            # Open a session in such a project using an explicitly created workspace.
            s.keys(b'\x01\x13');s.drain(0.4)
            global_ws = live / '.config' / 'termdesk' / 'workspace.toml'
            wait_for(global_ws.exists, 'workspace save did not complete')
            assert global_ws.stat().st_mode & 0o077 == 0, 'workspace exposes clipboard/history'
            buffers = list((live / '.config' / 'termdesk' / 'buffers').glob('*.buf.gz'))
            assert buffers and all(p.stat().st_mode & 0o077 == 0 for p in buffers)
            results.append('workspace and terminal buffers persist privately')

            s.detach()
            check_attach_without_terminal_reply(s)
            results.append('detach/reattach works without terminal probe replies')

            check_clients(s)
            results.append('clients get the app\'s modes, give them back and tell detach from end')
        finally:
            s.close()
        check_typing_at_start(root / 'answers', binary, answered=True)
        check_typing_at_start(root / 'silent', binary, answered=False)
        results.append('what is typed while a client starts arrives in the session')

        check_strange_paste(root / 'paste', binary)
        results.append('paste with an unfinished sequence arrives whole, and ends')

        # An inspected project config may autostart; an unapproved one may not.
        project = root / 'project'; project.mkdir()
        config = project / '.termdesk.toml'
        marker = project / 'autostart-marker'
        config.write_text('[[autostart]]\ncommand = "/bin/sh"\n'
                          f'args = ["-c", "printf trusted > {marker}"]\n')
        trust_root = root / 'trust-session'; trust_root.mkdir()
        s = Session(binary, trust_root, 'untrusted', project)
        try:
            s.drain(0.4)
            assert not marker.exists(), 'untrusted config executed'
            s.cli('trust', str(config))
        finally:
            s.close()
        s = Session(binary, trust_root, 'trusted', project)
        try:
            wait_for(marker.exists, 'approved config did not autostart')
        finally:
            s.close()
        marker.unlink()
        config.write_text(config.read_text() + '# changed contents\n')
        s = Session(binary, trust_root, 'changed', project)
        try:
            s.drain(0.4)
            assert not marker.exists(), 'changed config inherited trust'
        finally:
            s.close()
        results.append('project autostart requires unchanged approved contents')

        # Explicit project sessions persist locally even without .termdesk.toml.
        bare_project = root / 'bare-project'; bare_project.mkdir()
        bare_root = root / 'bare-session'; bare_root.mkdir()
        s = Session(binary, bare_root, 'bare', bare_project, project_dir=bare_project)
        try:
            s.open_shell(); s.keys(b'\x01\x13'); s.drain(0.3)
            local = bare_project / '.termdesk-workspace.toml'
            wait_for(local.exists, 'project without config saved to wrong location')
            assert not (bare_root / '.config' / 'termdesk' / 'workspace.toml').exists()
        finally:
            s.close()
        results.append('project without config saves to its own workspace')

        # Exercise a real editor when available; capture must leave unsaved text alone.
        editor = shutil.which('nvim')
        if editor:
            editor_project = root / 'editor-project'; editor_project.mkdir()
            document = editor_project / 'document.txt'; document.write_text('original\n')
            editor_config = editor_project / '.termdesk.toml'
            editor_config.write_text('[[autostart]]\ncommand = ' + json.dumps(editor)
                                     + '\nargs = ["--clean", ' + json.dumps(str(document)) + ']\n')
            editor_root = root / 'editor-session'; editor_root.mkdir()
            s = Session(binary, editor_root, 'approve-editor', editor_project)
            try:
                s.cli('trust', str(editor_config))
            finally:
                s.close()
            s = Session(binary, editor_root, 'editor', editor_project)
            try:
                s.drain(0.4); s.keys(b'iUNSAVED '); s.drain(0.2)
                s.keys(b'\x01\x13'); s.drain(0.3)
                assert document.read_text() == 'original\n', 'capture wrote editor document'
                # The save action returns to window-management mode.
                s.keys(b'i'); s.drain(0.1)
                s.keys(b'\x1b'); s.drain(0.15)
                s.keys(b':wq\r'); s.drain(0.3)
                wait_for(lambda: document.read_text().startswith('UNSAVED '),
                         'explicit editor save did not work')
            finally:
                s.close()
            results.append('real Neovim capture preserves unsaved edits')
        else:
            print('SKIP: real Neovim check (nvim unavailable)', flush=True)

        # A copied workspace is untrusted, then becomes restorable through CLI trust.
        ws_root = root / 'restore-session'; ws_root.mkdir()
        source = live / '.config' / 'termdesk' / 'workspace.toml'
        wsdir = ws_root / '.config' / 'termdesk'; wsdir.mkdir(parents=True)
        target = wsdir / 'workspace.toml';target.write_bytes(source.read_bytes())
        s = Session(binary, ws_root, 'untrusted-restore', ws_root)
        try:
            original = target.read_bytes()
            assert b'Terminal 1' not in s.drain(0.1), 'untrusted workspace rendered saved window'
            s.cli('trust', str(target))
        finally:
            s.close()
        s = Session(binary, ws_root, 'trusted-restore', ws_root)
        try:
            restored = ws_root / 'restored-input'
            s.command(f"printf restored > '{restored}'")
            wait_for(restored.exists, 'restored terminal did not receive input')
            # Closing while output is active must complete through the app loop.
            s.command("seq 1 5000")
            s.keys(b'\x01\x17'); s.drain(0.1); s.keys(b'\r'); s.drain(0.3)
            s.keys(b'\x01\x11'); s.drain(0.1); s.keys(b'\r')
            wait_for(lambda: s.server.poll() is not None, 'quit hung after terminal output', timeout=5)
            assert s.server.returncode == 0
        finally:
            s.close()
        results.append('trusted workspace restore, active-output close and quit')

        if Path('/proc/self/exe').exists():
            second = root / 'td-second'
            subprocess.run(['go', 'build', '-ldflags=-s -w', '-o', second, './cmd/termdesk'], cwd=REPO, check=True)
            check_input_during_restart(root, binary, second)
            results.append('keys and pastes during restarts arrive unchanged')
            check_restart(root, binary, second, build_incompatible(root))
            results.append('programs go on while the build is replaced')
            if old := build_old(root):
                check_restart_of_old_session(root, old, second)
                results.append('session of an old build is left alone by a restart')
            else:
                print(f'SKIP: restart of an old session (cannot build {OLD_COMMIT})', flush=True)
        else:
            print('SKIP: restart in place (no /proc)', flush=True)

    for result in results:
        print('PASS:', result, flush=True)
    print(f'{len(results)} isolated end-to-end checks passed', flush=True)


if __name__ == '__main__':
    main()
