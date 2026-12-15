// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
)

// Error codes (B12). The frontend says a failure in the user's language
// by its code, not by its English text, which a rewording would break.
// A code is the i18n key the frontend shows the error by; a test checks
// each one is a key there.

type errorCode struct {
	err  error
	code string
}

var errorCodes = []errorCode{
	// First: a fault this computer may have (signing stopped until a
	// restart) is said as one, whatever else wraps it, such as an
	// activation's keys that no longer give their record
	{pq.ErrSigningFault, "pq.err.signingFault"},
	{pq.ErrFaultLatched, "pq.err.signingFault"},
	{ErrPQNoDeployment, "pq.err.noDeployment"},
	{pq.ErrNoDeployment, "pq.err.noDeployment"},
	{pq.ErrDeploymentList, "pq.err.noDeployment"},
	{pq.ErrCodeMismatch, "pq.err.codeMismatch"},
	{pq.ErrFeeCap, "pq.err.feeCap"},
	{pq.ErrNoBasePrice, "pq.err.noPrice"},
	{pq.ErrGasPrice, "pq.err.noPrice"},
	{ErrPQRelayCount, "pq.relays.tooMany"},
	{ErrPQRelayURL, "pq.relays.invalid"},
	{ErrConfirmations, "settings.confirmations.range"},
	{ErrPQFeeReserve, "pq.err.feeReserve"},
	{ErrPQNothingFound, "pq.err.nothingFound"},
	{ErrPQRestorePending, "pq.err.restorePending"},
	{ErrPQRestoreWaiting, "pq.err.blocked"},
	{ErrPQRestoreNotAsked, "pq.err.restoreNotAsked"},
	{ErrPQNoRelayer, "pq.err.noRelayer"},
	{ErrPQNoRelayerNow, "pq.err.noRelayerNow"},
	{ErrPQPriceChanged, "pq.err.priceChanged"},
	{ErrPQGasNonceTaken, "pq.err.gasNonceTaken"},
	{ErrPQGasNonceNoRoute, "pq.err.gasNonceNoRoute"},
	{ErrPQGasNonceLapsed, "pq.err.gasNonceLapsed"},
	{ErrPQMayBeOut, "pq.err.mayBeOut"},
	{ErrPQRefusedMayHaveRun, "pq.err.refusedMayHaveRun"},
	{ErrPQNoRelayerCancel, "pq.err.noRelayerCancel"},
	{ErrPQNoFunds, "pq.err.noFunds"},
	{ErrPQNotWaiting, "pq.err.notWaiting"},
	{ErrPQBumpTooHigh, "pq.err.bumpTooHigh"},
	{ErrPQBumpReserve, "pq.err.bumpReserve"},
	{ErrPQSimulation, "pq.err.simulation"},
	{ErrPQUnknownQueue, "pq.err.unknownQueue"},
	{ErrPQQueueFull, "pq.err.queueFull"},
	{ErrPQRemovePending, "pq.err.removePending"},
	{ErrPQRemoveActivating, "pq.err.removeActivating"},
	{ErrPQRemoveHeld, "pq.err.removeHeld"},
	{ErrPQPayerRaced, "pq.err.payerRaced"},
	{ErrPQPayerWaiting, "pq.err.payerWaiting"},
	{ErrPQPayerHeld, "pq.err.payerHeld"},
	{ErrPQReserveDrained, "pq.err.reserveDrained"},
	{ErrPQReserveFull, "pq.err.reserveFull"},
	{ErrPQCreateRaced, "pq.err.createRaced"},
	{ErrPQAccountGap, "pq.err.accountGap"},
	{ErrPQNotDeployed, "pq.err.notDeployed"},
	{ErrPQActivation, "pq.err.activation"},
	{ErrPQAlreadyActive, "pq.err.alreadyActive"},
	{ErrPQAlreadyWatch, "pq.err.alreadyWatch"},
	{ErrPQDeploying, "pq.err.deploying"},
	{ErrPQKeyMismatch, "pq.err.keyMismatch"},
	{ErrPQDeprecated, "pq.err.deprecated"},
	{ErrUnknownPQ, "pq.err.unknown"},
	// Before the checks' own: an activation's dry run is said as its own
	{ErrPQActivationCheck, "pq.err.activationCheck"},
	{pq.ErrLiveness, "pq.err.checks"},
	{pq.ErrDryRun, "pq.err.checks"},
	{ErrSeedOwnsPQ, "wallet.err.seedOwnsPQ"},
	{ErrOwnerSeedLength, "wallet.err.ownerSeedLength"},
	{ErrNoticesInvalid, "wallet.err.notices"},
	{ErrWrongPassword, "wallet.err.wrongPassword"},
	{ErrLocked, "wallet.err.locked"},
	{ErrWeakPassword, "wallet.err.weakPassword"},
	{ErrLongPassword, "wallet.err.longPassword"},
	{ErrUnknownAccount, "wallet.err.unknownAccount"},
	{ErrAccountExists, "wallet.err.exists"},
	{ErrBadPrivateKey, "wallet.err.badKey"},
	{ErrBadKeyfile, "wallet.err.badKeyfile"},
	{ErrBadRecipient, "wallet.err.badRecipient"},
	{ErrBadChecksum, "wallet.err.badChecksum"},
	{ErrBadAmount, "wallet.err.badAmount"},
	{ErrBadFee, "wallet.err.badFee"},
	{ErrFeeTooLow, "wallet.err.feeTooLow"},
	{ErrNodeStopped, "wallet.err.nodeStopped"},
	{ErrNodeSyncing, "wallet.err.syncing"},
	{ErrNoPeers, "wallet.err.noPeers"},
	{ErrInsufficientFee, "wallet.err.insufficient"},
	{ErrRequote, "wallet.err.requote"},
	{ErrSeedExists, "wallet.err.seedExists"},
	{ErrAccountsInWallet, "wallet.err.accountsInWallet"},
	{ErrPQLegPath, "wallet.err.pqLegPath"},
	{ErrBadMnemonic, "wallet.err.badMnemonic"},
	{ErrLongPassphrase, "wallet.err.longPassphrase"},
	{ErrUnknownSeed, "wallet.err.unknownSeed"},
	{ErrNoPassword, "wallet.err.noPassword"},
	{ErrNeedsSetup, "wallet.err.needsSetup"},
	{ErrWatchOnly, "wallet.err.watchOnly"},
	{ErrHardwareUnsupported, "hardware.err.unsupported"},
	{ErrHardwareNoDevice, "hardware.err.noDevice"},
	{ErrHardwareUnknown, "hardware.err.unknown"},
	{ErrHardwareMismatch, "hardware.err.mismatch"},
	{ErrHardwareDenied, "hardware.err.denied"},
	{ErrHardwareLocked, "hardware.err.locked"},
	{ErrHardwareAppClosed, "hardware.err.appClosed"},
	{ErrHardwareNotReady, "hardware.err.notReady"},
	{ErrHardwareBusy, "hardware.err.busy"},
	{ErrHardwarePIN, "hardware.err.pin"},
	{ErrHardwareAccess, "hardware.err.access"},
	{ErrHardwareBlind, "hardware.err.blind"},
	{ErrUSBSetupCancelled, "hardware.err.setupCancelled"},
	{ErrUnknownHardwareWallet, "hardware.err.unknownWallet"},
	{ErrTxNotWaiting, "wallet.err.notWaiting"},
	{ErrNotYourTx, "wallet.err.notYourTx"},
	{ErrHistoryPartial, "wallet.history.err.partial"},
	{errHistoryHash, "wallet.history.err.hash"},
	{errHistoryPath, "wallet.history.err.path"},
	{ErrOfflineSigner, "offline.err.signer"},
	{ErrRequestFormat, "offline.err.format"},
	{ErrRequestVersion, "offline.err.version"},
	{ErrRequestChain, "offline.err.chain"},
	{ErrRequestData, "offline.err.data"},
	{ErrRequestGas, "offline.err.gas"},
	{ErrRequestFeeCap, "offline.err.feeCap"},
	{ErrRequestTampered, "offline.err.tampered"},
	{ErrRequestAccount, "offline.err.account"},
	{ErrRequestUnknown, "offline.err.unknown"},
	{ErrRequestMemo, "offline.err.memo"},
	{ErrSignedFormat, "offline.err.signedFormat"},
	{ErrSignedMismatch, "offline.err.mismatch"},
	{ErrSignedChain, "offline.err.chain"},
	{ErrSignedSender, "offline.err.sender"},
	{ErrSignedNonceUsed, "offline.err.nonceUsed"},
	{ErrNotWatchOnly, "offline.err.notWatch"},
	{ErrOfflineFeeCap, "offline.err.feeCapZero"},
	{errOfflineOnlyOnline, "offline.err.signer"},
	{ErrMessageText, "message.err.text"},
	{ErrBadSignature, "message.err.signature"},
	{ErrMessageAddress, "message.err.address"},
	{ErrMessageRequest, "message.err.request"},
	{ErrMessageSigned, "message.err.signed"},
	{ErrMessageTampered, "message.err.tampered"},
	{ErrContactName, "contacts.err.name"},
	{ErrContactNote, "contacts.err.note"},
	{ErrContactExists, "contacts.err.exists"},
	{ErrContactNameUsed, "contacts.err.nameUsed"},
	{ErrContactUnknown, "contacts.err.unknown"},
	{ErrContactsFull, "contacts.err.full"},
	{ErrContactsFile, "contacts.err.file"},
	{ErrKeyMismatch, "wallet.err.keyMismatch"},
	{ErrSetupMismatch, "wallet.err.setupMismatch"},
	{ErrWrongFilePassword, "wallet.err.wrongFilePassword"},
	{ErrWalletDirGone, "wallet.err.dirGone"},
	{errSealed, "wallet.err.sealed"},
	{errVaultDamaged, "wallet.err.sealed"},
	{ErrStorageNotAbs, "storage.err.notAbs"},
	{ErrStorageInside, "storage.err.inside"},
	{ErrStorageNotEmpty, "storage.err.notEmpty"},
	{ErrStorageBusy, "storage.err.busy"},
}

// ErrorCode is err's stable code for the frontend, or "" when it has none.
// A wrapped error has its wrapped one's code.
func ErrorCode(err error) string {
	if err == nil {
		return ""
	}
	for _, c := range errorCodes {
		if errors.Is(err, c.err) {
			return c.code
		}
	}
	return ""
}
