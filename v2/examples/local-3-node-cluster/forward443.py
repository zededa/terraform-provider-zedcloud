# Forward 192.168.169.100:443 -> 127.0.0.1:443 so the virtual EVE nodes can reach
# the minikube tunnel, which only listens on 127.0.0.1.
# Add the alias first, then run this with sudo:
#   sudo ifconfig lo0 alias 192.168.169.100/32
#   sudo python3 forward443.py
import asyncio

async def pipe(r, w):
    try:
        while True:
            d = await r.read(65536)
            if not d:
                break
            w.write(d)
            await w.drain()
    except Exception:
        pass
    finally:
        w.close()

async def handle(r, w):
    try:
        R, W = await asyncio.open_connection("127.0.0.1", 443)
    except Exception:
        w.close()
        return
    await asyncio.gather(pipe(r, W), pipe(R, w))

async def main():
    s = await asyncio.start_server(handle, "192.168.169.100", 443)
    print("forwarding 192.168.169.100:443 -> 127.0.0.1:443", flush=True)
    await s.serve_forever()

asyncio.run(main())
