import { Server } from "node:net";

const port = Number(process.env.PORT);
const socket = process.env.WHIRLWIND_PLAYWRIGHT_SOCKET;
const listen = Server.prototype.listen;

Server.prototype.listen = function (...args) {
  const options = args[0];
  const requested = typeof options === "object" && options !== null ? options.port : options;
  const host =
    typeof options === "object" && options !== null
      ? options.host
      : typeof args[1] === "string"
        ? args[1]
        : undefined;
  if (Number(requested) !== port || (host && !["127.0.0.1", "localhost"].includes(host))) {
    return listen.apply(this, args);
  }
  const address = this.address;
  this.address = function () {
    const value = address.call(this);
    return value === socket ? { address: "127.0.0.1", family: "IPv4", port } : value;
  };
  const callback = typeof args.at(-1) === "function" ? [args.at(-1)] : [];
  return listen.call(this, { path: socket }, ...callback);
};
