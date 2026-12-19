# Docker compose

The docker-compose provides an app container for Bee.
To prepare your machine to run docker compose execute

```bash
mkdir -p bee && cd bee
wget -q https://raw.githubusercontent.com/ethersphere/bee/master/packaging/docker/docker-compose.yml
wget -q https://raw.githubusercontent.com/ethersphere/bee/master/packaging/docker/env -O .env
```

Set all configuration variables inside `.env`

Select the node mode with `BEE_NODE_MODE` (`full`, `light`, `ultra-light`, or `bootnode`). A full node needs `BEE_BLOCKCHAIN_RPC_ENDPOINT` and implies swap, chequebook and storage incentives; a bootnode also needs it but implies none of them.

Bee requires an Ethereum endpoint to function. Obtain a free Infura account and set:

- `BEE_BLOCKCHAIN_RPC_ENDPOINT=wss://sepolia.infura.io/ws/v3/xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx`

Set bee password by either setting `BEE_PASSWORD` or `BEE_PASSWORD_FILE`

If you want to use password file set it to

- `BEE_PASSWORD_FILE=/password`

Mount password file local file system by adding

```yaml
- ./password:/password
```

to bee volumes inside `docker-compose.yml`

The HTTP API is published only on `127.0.0.1:1633` of the host. To change the host address or port set `API_ADDR`, for example `API_ADDR=1633` to publish it on all interfaces. The API has no authentication, so do not expose it to untrusted networks.

Options that take a list, like `BEE_BOOTNODE` or `BEE_STATIC_NODES`, are separated by spaces.

Start it with

```bash
docker-compose up -d
```

From logs find URL line with `on sepolia you can get both sepolia eth and sepolia bzz from` and prefund your node

```bash
docker-compose logs -f bee-1
```

Update services with

```bash
docker-compose pull && docker-compose up -d
```

## Running multiple Bee nodes

It is easy to run multiple bee nodes with docker compose by adding more services to `docker-compose.yaml`
To do so, open `docker-compose.yaml`, copy lines 4-54 and past this after line 54 (whole bee-1 section).
In the copied lines, replace all occurrences of `bee-1` with `bee-2` and adjust the `API_ADDR` and `P2P_ADDR` to respectively `1733`, `1734.`
Lastly, add your newly configured services under `volumes` (last lines), such that it looks like:

```yaml
volumes:
  bee-1:
  bee-2:
```

If you want to create more than two nodes, simply repeat the process above, ensuring that you keep unique name for your bee services and update the ports
