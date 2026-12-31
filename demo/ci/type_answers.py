"""Runs a command in a terminal and types answers, like a visitor does.

usage: type_answers.py <command>...
stdin: one line per question: <text of the question> => <answer>
"""
import os, pty, sys

questions = [line.rstrip("\n").split(" => ") for line in sys.stdin if line.strip()]
sys.stdin.close()
pid, terminal = pty.fork()
if pid == 0:
    os.execvp(sys.argv[1], sys.argv[1:])
seen = b""
while True:
    try:
        data = os.read(terminal, 4096)
    except OSError:  # Linux: the command closed the terminal
        break
    if not data:
        break
    os.write(1, data)
    seen += data
    if questions and questions[0][0].encode() in seen:
        os.write(terminal, questions.pop(0)[1].encode() + b"\n")
        seen = b""
code = os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1])
if questions:
    sys.exit(f"never asked: {questions[0][0]}")
sys.exit(code)
