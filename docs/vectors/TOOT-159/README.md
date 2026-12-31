# Test vectors for composite signatures

The complete files of the worked example in [ARCHITECTURE.md](../../../ARCHITECTURE.md#worked-example-for-composite-signatures). No code reads them yet.

**Every key here is public test material. Never use one for a feed.**

| Path | What it is |
| --- | --- |
| `index/` | The payload of index version 2, without its two zero-filled `padding/` files |
| `index-version-2.txt` | The index-version statement |
| `feed-key-1.private.txt` | A private key file |
| `root.dht-item`, `keys.dht-item`, `record.dht-item` | Ready-to-put items: the root item, and the key item and the record with their carriers |
| `freeze/` | A freeze of feed key 1 after entry 1, and trustee 1's item for it |
| `check-signature.sh` | Checks one signature of a statement with OpenSSL 3.5 or later |

For example, the operator's signature on the first key statement:

```
sh check-signature.sh index/keys/owukniv5fd6pdpbcbekln24znouo23zcdamyetiuclaohtnbyvdq.txt index/key-statements/1-*.txt "$(mktemp -d)/work"
```

It checks the line of the signer whose key file it gets, so a freeze with three signatures takes three runs. The last argument is a folder that the script creates. Set `OPENSSL` to use another `openssl` than the one in the path. The script reads files that start with a two-line signed body: key statements and the index-version statement. A run's signers sign the run message instead, which no file holds.
