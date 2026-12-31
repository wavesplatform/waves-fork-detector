**Waves Fork Detector** is a service that registers forks in the Waves network.

## How it works

To register forks, Fork Detector connects to all available nodes and also allows other nodes to connect to it. The service receives network messages about key-blocks and micro-blocks and builds a graph of all acquired blocks and their forks.

The service stores brief information about blocks, which includes:
* Block ID
* Parent Block ID
* Generator's Address
* Block Timestamp
* Block's Base Target

For every chain, the `Score` value is calculated. By comparing the scores of different chains, we can determine the main chain. The score of a chain depends on the cumulative balance of its generators. That's why the chain created by generators with a greater cumulative balance will have a higher `Score` value and will be the main chain. The main chain is marked by the `true` value in the `longest` field.

For every fork, the pointer to the latest block of the fork, called `head`, is stored. For any two different chains, it is possible to find the last common block (field `last_common_block`). For the main chain, the value of `last_common_block` is always the same as `head_block`, and the length of the fork (field `length`) is always 0.

For any alternative fork different from the main chain (forks are always compared to the main chain), the last common block is the block after which the chains diverged, and the length of the fork is equal to the number of blocks generated on that fork.

If the alternative chain has the same block ID in the `head_block` and `last_common_block` fields, and the `length` is zero, that means the node on the fork is stalled and doesn’t generate or accept any blocks.

For every node that has ever connected, there is a link to the last block received from that node, called `leash`. When receiving updates from a node, Fork Detector updates the `leash` for that node. For disconnected nodes, the `leash` points to the last received block.

### Block graph initialization

On the first run, Fork Detector builds the graph of blocks starting from the Genesis block in the same way as a node does. During the initial graph build, the number of alternative chains is minimal.

### Supported IP address versions

Fork Detector supports only IPv4 addresses. This limitation exists due to the Waves network protocol, which exclusively uses IPv4 addresses when exchanging information about nodes.

### Multiple nodes on the same IP address

Fork Detector identifies a node by its IP address and the nonce from its handshake. The identifier is written as `IP-nonce`, for example `159.69.126.149-325196`. So, multiple nodes running on the same IP address, for example behind NAT, are different peers: each one has its own connection, Score, `leash` and place in the list of forks.

The API accepts both forms where a node has to be selected: the identifier `IP-nonce` selects the single node, and a plain IP address selects all nodes on that address.

A node gets a new nonce on every start, so a restarted node returns as a new peer. To avoid loading its history from the genesis block again, the new peer takes over the `leash` of a peer on the same IP address that is not connected at the moment. The record of the previous peer that listened on the same address and port is removed.

Network addresses to connect to are stored separately from peers and are identified by IP address and port, because nothing else is known about the node behind an address before a handshake. So, Fork Detector can connect to several nodes that listen on different ports of the same IP address.

Databases created by previous versions are converted automatically at the first start: peers and their `leashes` were identified by IP address only.

### Version selection

One must provide a list of protocol versions supported by Fork Detector. Connecting to nodes with different versions allows the detection of alternative chains that may arise due to lag or the inability of some generators to update during a Waves network upgrade.
When establishing an outgoing connection to a new node, Fork Detector attempts to handshake with each version from the list until a successful connection is made. For incoming connections from unknown nodes, Fork Detector responds with the version received from the node if that version is included in the list.

## HTTP API Methods

Full API documentation in the OpenAPI format is available at the `/api/` endpoint with Swagger UI.

### `GET` `/api/peers/all`

The method returns a list of all known nodes: the nodes that sent a handshake to Fork Detector at least once. Network addresses that were only received from other nodes are returned by the method [GET /api/addresses](#get-apiaddresses).

Reply example:
```json
[
  {
    "id": "79.199.35.153-325196",
    "address": "79.199.35.153:6868",
    "nonce": 325196,
    "name": "node",
    "version": "1.5.8",
    "state": 1,
    "score": 967109273317885729102590,
    "last_seen": "2024-11-06T12:26:11Z"
  }
]
```

Reply fields:
* `id` - identifier of the node in the form of `IP-nonce`.
* `address` - IP address of the node and the port from its declared address. The port has a zero value if the node declared no address, for example a node behind NAT.
* `nonce` - nonce from the handshake of the node.
* `name` - name of the node.
* `version` - node’s version.
* `state` - state of the node:
    * `1` `Connected` - successful connection was made, and the network byte and version are acceptable.
    * `2` `Hostile` - successful connection was established, but the network byte or version is not acceptable.
* `score` - last known value of the Score; `null` value if the node did not report it.
* `last_seen` - time of the last activity of the node: the last successful handshake, Score update or disconnection.

Records without `last_seen` receive the current time during pruning after an upgrade.

Pruning runs at startup and every hour. Nodes and addresses that were not seen for 30 days are removed from storage, except connected nodes, configured seed addresses and addresses with pending connections. When other nodes request known peers, Fork Detector replies only with nodes that have connected successfully at least once, have a known listening port, and are connected at the moment or were seen within the last 96 hours (at most 1000 addresses).

### `GET` `/api/peers/{address}`

The method returns the list of known nodes selected by the `address` parameter: all nodes on the given IP address, or the single node with the given identifier `IP-nonce`. The list is empty if no nodes are known.

Request examples:
```bash
curl -X GET "http://127.0.0.1:8080/api/peers/79.199.35.153"
curl -X GET "http://127.0.0.1:8080/api/peers/79.199.35.153-325196"
```

Reply fields are the same as those for the method [GET /api/peers/all](#get-apipeersall).

### `GET` `/api/addresses`

The method returns a list of all known network addresses of nodes. These are the configured seeds, the addresses received from other nodes during the known node exchange, and the addresses declared by connected nodes. A connection to all of them is not guaranteed.

Reply example:
```json
[
  {
    "address": "79.199.35.153:6868",
    "version": "1.5.0",
    "state": 0,
    "next_attempt": "2024-11-06T12:36:11Z",
    "last_seen": "2024-11-06T12:26:11Z"
  }
]
```

Reply fields:
* `address` - IP address and port to connect to.
* `version` - version to use in the next connection attempt; after a successful connection it is the version of the node.
* `state` - state of the address:
    * `0` `Unknown`- no successful connection was made to the address.
    * `1` `Connected` - successful connection was made, and the network byte and version are acceptable.
    * `2` `Hostile` - successful connection was established, but the network byte or version is not acceptable. Fork Detector does not connect to such address anymore.
* `next_attempt` - time when the next attempt to connect to the address is allowed. This field is used during version selection (see the section [Version Selection](#version-selection)).
* `last_seen` - time of the last successful connection to the address or disconnection from it. For an address that was never connected, it is the time when the address was discovered.

### `GET` `/api/peers/friendly`

The method returns a list of node addresses to which a successful connection was established (state has a value of 1). The list may include addresses where a successful connection was made in the past but is no longer possible.

Reply example:
```json
[
  {
    "address": "43.156.30.21:0",
    "nonce": 547183,
    "name": "-my-testnet-node",
    "version": "1.5.8",
    "state": 1,
    "next_attempt": "2024-11-06T12:36:11Z",
    "score": 967128354984173501468049,
    "last_seen": "2024-11-06T12:26:11Z"
  }
]
```

Reply fields are the same as those for the method [GET /api/peers/all](#get-apipeersall).

### `GET` `/api/connections`

The method returns a list of addresses of nodes that are connected at the time of the request.

Reply example:
```json
[
  {
    "address": "43.156.30.21:0",
    "nonce": 547183,
    "name": "-my-testnet-node",
    "version": "1.5.8",
    "state": 1,
    "next_attempt": "2024-11-06T12:36:11Z",
    "score": 967129143986158086525130,
    "last_seen": "2024-11-06T12:26:11Z"
  }
]
```

Reply fields are the same as those for the method [GET /api/peers/all](#get-apipeersall).

### `GET` `/api/heads/`

A service method that returns the list of `heads` of all chains.

Reply example:
```json
[
  {
    "number": 59,
    "id": "4Seud85Bghk1pJxrK4wyW92zW2xTkCuaVpv9PNxnAyp4",
    "height": 4175639,
    "score": 946311268021761697586482,
    "timestamp": "2022-11-12T11:44:01.043Z"
  }
]
```

Reply fields:
* `number` — sequential number of a head.
* `id` — last block ID of the chain that the `head` is pointing to.
* `height` — height of the last block in the chain (number of blocks in the chain).
* `score` — calculated value of the `Score` for the chain.
* `timestamp` — timestamp of the last block.

### `GET` `/api/leashes`

A service method that returns the list of `leashes` that link nodes to their last blocks.

Reply example:
```json
[
  {
    "block_id": "ApMd6i85Xmy2ppLADRwkMm7oDmrU2gswtcWwkDNdKnjt",
    "height": 4427078,
    "score": 967109273317885729102590,
    "timestamp": "2024-11-07T13:12:43.06Z",
    "generator": "3PQ9hZ36dyXGcqabcrHXsjP9PaQMqy69yeE",
    "peers_count": 1,
    "peers": [
      "52.203.105.100-325196"
    ]
  }
]
```

Reply fields:
* `block_id` — block ID.
* `height` — block height.
* `score` — calculated `Score` value for the chain up to the `block_id` block.
* `timestamp` — block creation timestamp.
* `generator` — block generator’s address.
* `peers_count` — number of nodes that report the  block.
* `peers` — list of identifiers of nodes that report the block.

### `GET` `/api/status`

The method provides brief information about the Fork Detector service.

Reply example:
```json
{
  "version": "v0.3.3-4-g475be2f",
  "short_forks_count": 371,
  "long_forks_count": 76,
  "addresses_count": 2540,
  "all_peers_count": 1993,
  "friendly_peers_count": 737,
  "connected_peers_count": 156,
  "goroutines_count": 579
}
```

Reply fields:
* `version` — the version of Fork Detector.
* `short_forks_count` — the number of alternative chains with a length of fewer than 5 blocks.
* `long_forks_count` — the number of alternative chains with a length of more or equal than 5 blocks.
* `addresses_count` — the number of known network addresses.
* `all_peers_count` — the number of known nodes.
* `friendly_peers_count` — the number of successfully connected nodes.
* `connected_peers_count` — the number of ongoing connections.
* `goroutines_count` — the number of goroutines.

### `GET` `/api/forks`

The method returns the list of all chains. A chain is returned if at least one node is pointing to it. The list may contain chains that are no longer active.

Request parameters:
* `peers` — a comma-separated list of node identifiers `IP-nonce` and IP addresses. An IP address selects all nodes on it. The reply will contain only information for the selected nodes. If the list is empty or the parameter is missing, all chains will be returned.

Request example:
```bash
curl -X GET "http://127.0.0.1:8080/api/forks?peers=78.46.193.104,78.46.163.61-325196,135.181.47.20,88.99.139.9"
```

Reply example:
```json
[
  {
    "longest": false,
    "head_block": "6i1F61esPX8Gbyhs14Df39e1ewS5CnnLJVkehjg7D4aA",
    "head_timestamp": "2024-11-07T17:48:58.065Z",
    "head_generator": "3PA1KvFfq9VuJjg45p2ytGgaNjrgnLSgf4r",
    "head_height": 4427350,
    "score": 967130510550401075525343,
    "peers_count": 1,
    "peers": [
      "209.145.51.189"
    ],
    "last_common_block": "6i1F61esPX8Gbyhs14Df39e1ewS5CnnLJVkehjg7D4aA",
    "length": 0
  }
]
```

Reply fields:
* `longest` — indicates the longest chain, with a value of true for the main chain.
* `head_block` — ID of the last block in the chain.
* `head_timestamp` — timestamp of the last block creation.
* `head_generator` — address of the generator of the last block.
* `head_height` — height of the last block in the chain.
* `score` — calculated `Score` value for the chain.
* `peers_count` — number of nodes on the chain.
* `peers` — list of identifiers of the nodes on the chain.
* `last_common_block` — ID of the last common block with the main chain.
* `length` — length of the chain, i.e., the number of blocks on the alternative chain since it diverged from the main chain.

### `GET` `/api/longest`

Returns the main chain as a single fork object, the first entry of [GET /api/forks](#get-apiforks) for the same selection. The optional `peers` parameter accepts a comma-separated list of IP addresses and `IP-nonce` identifiers. A missing or empty filter includes all known nodes, even disconnected ones.

A malformed selector returns 400. If no chain matches, the response is 404.

Request example:
```bash
curl -X GET "http://127.0.0.1:8080/api/longest?peers=78.46.193.104,78.46.163.61-325196"
```

### `GET` `/api/active-forks`

The method returns a list of chains linked to the currently connected nodes.

Request parameters:
* `peers` — a comma-separated list of node identifiers `IP-nonce` and IP addresses. An IP address selects all nodes on it. The reply will contain only information for the selected nodes. If the list is empty or the parameter is missing, all chains will be returned.

Request example:
```bash
curl -X GET "http://127.0.0.1:8080/api/active-forks?peers=78.46.193.104,78.46.163.61,135.181.47.20,88.99.139.9"
```

Reply example:
```json
[
  {
    "longest": false,
    "head_block": "4Seud85Bghk1pJxrK4wyW92zW2xTkCuaVpv9PNxnAyp4",
    "head_timestamp": "2022-11-12T11:44:01.043Z",
    "head_generator": "3P61vXQdD3ykzwcVWabWjGAN4Vp9Go2macT",
    "head_height": 4175639,
    "score": 946311268021761697586482,
    "peers_count": 1,
    "peers": [
      "165.227.41.193"
    ],
    "last_common_block": "DhGK9NAM1ud9Jts1mabkfHDZXpNKhPbJV5ChTRStb2kW",
    "length": 96
  }
]
```

Reply fields are the same as those for the method [GET /api/forks](#get-apiforks).

### `GET` `/api/fork/{address}`

The method returns information about the chain linked to the given node. This method is useful for quickly checking the node’s fork.

The `address` parameter is either the identifier of the node `IP-nonce` or an IP address:
* for an identifier the reply is the chain of the node;
* for an IP address the reply is the list of chains of all nodes on that address, each chain only once.

Request examples:
```bash
curl -X GET "http://127.0.0.1:8080/api/fork/78.46.193.104-325196"
curl -X GET "http://127.0.0.1:8080/api/fork/78.46.193.104"
```

Reply example for an identifier:
```json
{
  "longest": true,
  "head_block": "yaUGcPLA5PCocexUCsigWSrnSFUMJxoGfias2yKM5J5",
  "head_timestamp": "2024-11-07T18:15:58.837Z",
  "head_generator": "3PLp1QsFxukK5nnTBYHAqjz9duWMriDkHeT",
  "head_height": 4427381,
  "score": 967132832313917783152756,
  "peers_count": 115,
  "peers": [
    "3.75.7.51-764201",
	...
    "217.168.76.86-12094"
  ],
  "last_common_block": "yaUGcPLA5PCocexUCsigWSrnSFUMJxoGfias2yKM5J5",
  "length": 0
}
```

Reply fields are the same as those for the method [GET /api/forks](#get-apiforks).

### `GET` `/api/fork/{address}/generators/{blocks}`

The method returns an aggregated list of generator addresses for the chain of the given node and for the specified number of the most recent blocks.

The `address` parameter is either the identifier of the node `IP-nonce` or an IP address. An IP address is accepted only while all nodes on it are on the same chain, otherwise the method replies with the status `409 Conflict` and the node has to be selected by its identifier.

Request example:
```bash
curl -X GET "http://127.0.0.1:8080/api/fork/45.33.22.96-325196/generators/10"
````

Reply example:
```json
[
  {
    "generator": "3PQ9hZ36dyXGcqabcrHXsjP9PaQMqy69yeE",
    "blocks": 4
  },
  {
    "generator": "3PFFEtf7YDCvB3CWPSVGZLFa5Y8PM1KjW5U",
    "blocks": 1
  },
  {
    "generator": "3P8RiVSaQU8ehGLJ5QQNQzyxqYWvWbQb7iC",
    "blocks": 1
  },
  {
    "generator": "3PFcMotvQA8vxzA9NFKFBz6AY7GXD1AgXKP",
    "blocks": 1
  },
  {
    "generator": "3PLp1QsFxukK5nnTBYHAqjz9duWMriDkHeT",
    "blocks": 1
  },
  {
    "generator": "3PGobRuQzBY9VbeKLaZqrcQtW26wrE9jFm7",
    "blocks": 1
  },
  {
    "generator": "3P9DEDP5VbyXQyKtXDUt2crRPn5B7gs6ujc",
    "blocks": 1
  }
]
```

Reply fields:
* `generator` — address of the block generator.
* `blocks` — number of blocks created by the generator in the last `{blocks}` blocks.

## Running Fork Detector

To start Fork Detector with minimal configuration, run the following command:

```bash
forkdetector -db [path_to_db] -peers [IP:PORT,...,IP:PORT] 
```

This command will start Fork Detector to work with the `MainNet` network in outgoing-only connection mode, with the local API available on port `8080`.

Available command-line parameters:
* `-db` - path to the directory where the database will be stored. **This parameter is required.**
* `-log-level` - logging level, default is `info`. Other possible values: `debug`, `info`, `warn`, and `error`.
* `-log-type` - logger output format, default is `pretty`. Other possible values: `text` and `json`.
* `-log-network` - log the operation of network stack, turned off by default.
* `-log-network-data` - log network messages as Base64 strings, turned off by default.
* `-blockchain-type` - network type, available values are `mainnet`, `testnet`, and `stagenet`. Default is `mainnet`.
* `-peers` - a comma-separated list of node addresses to initially connect to in the format `ip:port,...,ip:port`. **This parameter is required.**
* `-api` - the address at which the Fork Detector API will be available. The default is `localhost:8080`, meaning the API will be available locally on port `8080`.
* `-net` - the address at which the network interface for node connections will be available. The default is `localhost:6868`, meaning only local connections are allowed. To allow external connections, use `0.0.0.0:6868`.
* `-declared-address` - the address declared by Fork Detector for node connections. By default, this value is not set, and external connections are not available. The specified address must be a public IP of the server, and the port must match the value in the `-net` parameter.
* `-name` - he name of the node declared by Fork Detector. Default is `forkdetector`.
* `-versions` - the list of supported node versions for connection. The default is `1.5`. The format is `Major.Minor`, separated by commas (e.g., `1.5,1.4,1.3`).

## Building Fork Detector

Go version 1.23 must be installed to build the Fork Detector.

To build the project, run the following command:
```bash
make dist
```

The build result will be located in the `build/dist `directory as an archive with a name in the format `forkdetector_v{X.Y.Z}_{OS}_{ARCH}.[tar.gz|zip]`.
For now, the following operating systems are supported: `Linux`, `macOS`, and `Windows`. The `amd64` and `arm64` architectures are supported for `Linux` and `macOS`, while only the `amd64` architecture is supported for `Windows`.
