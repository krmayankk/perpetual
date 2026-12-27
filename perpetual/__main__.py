from __future__ import annotations

import argparse
import threading
from pathlib import Path

from . import sandbox
from .store import Store


def main() -> None:
    p = argparse.ArgumentParser(prog="perpetual", description=__doc__)
    p.add_argument("--home", type=Path, default=Path.home() / ".perpetual", help="where events and work are kept")
    sub = p.add_subparsers(dest="command", required=True)
    s = sub.add_parser("serve", help="start the engine and the live view")
    s.add_argument("--demo", action="store_true", help="use the scripted model: free, and always builds a calculator")
    s.add_argument("--cap", type=float, default=5.0, help="most to spend per day, in dollars (default 5)")
    s.add_argument("--port", type=int, default=8420)
    k = sub.add_parser("kill", help="stop everything now, even if the engine is stuck")
    k.add_argument("--run", type=int, help="stop only this run")
    sub.add_parser("release", help="allow new goals again after a kill")
    a = p.parse_args()

    if a.command == "kill":
        # Straight to the record and the containers: this must work when the server does not.
        Store(a.home / "events.db").kill(a.run)
        sandbox.remove_all(a.home, a.run)
        print("Stopped." if a.run else "Stopped. Nothing will start until `perpetual release`.")
    elif a.command == "release":
        Store(a.home / "events.db").release()
        print("Released. Killed runs stay stopped.")
    else:
        from .engine import Engine
        from .model import Claude, Scripted
        from .server import make_server
        sandbox.build_image()
        engine = Engine(a.home, Scripted() if a.demo else Claude(), a.cap)
        server = make_server(engine, a.port)
        threading.Thread(target=engine.serve, daemon=True).start()
        print(f"Open http://127.0.0.1:{a.port}  ({engine.model.name}, ${a.cap:.2f} a day)", flush=True)
        try:
            server.serve_forever()
        except KeyboardInterrupt:
            sandbox.remove_all(a.home)


if __name__ == "__main__":
    main()
