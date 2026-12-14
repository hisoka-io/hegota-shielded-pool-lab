# Sources

Checked 2026-12-14 unless noted. "Reused" means code or data in this repository; "read" means it informed the work.

| Source | Link | Licence | Use |
|---|---|---|---|
| go-ethereum, branch hegota-devnet-0, commit 8baec94e | https://github.com/ethereum/go-ethereum/tree/hegota-devnet-0 | LGPL-3.0 (library) | Imported as a library by `driver/`; patched by `patches/geth/lab-verify-cap-and-12907.patch`. Frame pool policy `core/txpool/framepool/prefix.go:31-35`, APPROVE `core/vm/instructions_frame.go`, 0xef0101 bytes `core/types/tx_setcode.go:42,73`, dev genesis `core/genesis.go:717` |
| go-ethereum, branch bogota-devnet-2, commit f71f4be8 | https://github.com/ethereum/go-ethereum/tree/bogota-devnet-2 | LGPL-3.0 (library) | Imported by `driver8250/`; patched by `patches/geth/lab-verify-cap-bogota.patch`. EIP-8250 nonce manager and keyed pre-check |
| EIP-8141 Frame Transaction | https://github.com/ethereum/EIPs/blob/master/EIPS/eip-8141.md | CC0-1.0 | Read: frame modes, APPROVE, validation prefix, MAX_VERIFY_GAS |
| ethereum/EIPs#12907 "approve only in VERIFY frames" (chfast), head 81110233, open on 2026-12-14 | https://github.com/ethereum/EIPs/pull/12907 | CC0-1.0 | Read; its static rule is the `LAB_EIP12907` switch |
| EIP-8250 Keyed Nonces and Ethereum Magicians t/28437 | https://github.com/ethereum/EIPs/blob/master/EIPS/eip-8250.md | CC0-1.0 | Read: single-use keys at MAX_NONCE_SEQ, nullifier-derived keys for privacy pools |
| EIP-7851 | https://github.com/ethereum/EIPs/blob/master/EIPS/eip-7851.md | CC0-1.0 | Read: 0xef0101 accounts |
| halo2-privacy-frames (GhostPool), sachindkagrawal15 | https://github.com/sachindkagrawal15/halo2-privacy-frames | MIT | Read: the self-paying pool frame layout and the safe settle pattern (mark first, owe on failure, settle gas floors, payout gas cap), which `LabPool.settleSafe` follows. No code copied. README at aff27810, read 2026-12-14: built at ETHGlobal Mumbai 2026 (lines 12, 266); verifier gas 292,418 on ethrex, 337k in revm (line 142) |
| "Frame Transactions and the Three Gates to Privacy", Toni Wahrstaetter | https://ethresear.ch/t/frame-transactions-and-the-three-gates-to-privacy/24666 | forum post | Read: mempool, FOCIL and validation gates for privacy withdrawals |
| nerolation/eip-8141-pseudo-privacy-pool-contract | https://github.com/nerolation/eip-8141-pseudo-privacy-pool-contract | none stated | Read only |
| MetaMask PQ account proof of concept, PR #48556 | https://github.com/MetaMask/metamask-extension/pull/48556 | custom | Read only: the same mempool storage constraint for validation |
| Howl protocol, hisoka-io/darkpool at b17ae056 | https://github.com/hisoka-io/darkpool | Apache-2.0 | Reused: the UltraHonk withdraw verifier runtime and one proof (fixtures/). Read: the withdraw statement layout (`packages/circuits/standard/withdraw/src/main.nr`) |
| eth-verifier-costs (companion research repository) | https://github.com/hisoka-io/eth-verifier-costs, commit bbcf4ae47ab5f8ac794617bbb913edb48c31648f | MIT OR Apache-2.0 | Source of the extracted fixture files and the verifier-alone gas figure (673,039) |
| Hardhat default accounts | https://hardhat.org/hardhat-network/docs/reference | MIT | The proof's recipient is Hardhat's public default account 16 address; no key is used here |
