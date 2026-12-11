import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:pinput/pinput.dart';
import 'package:sailry_bridge/bridge.dart';
import '../../demo/connection.dart';
import '../../l10n/strings.dart';
import '../../runtime/session.dart';
import '../../ui/form.dart';
import '../../ui/segments.dart';
import '../../ui/theme.dart';

enum _PairMode { ticket, code }

class PairForm extends StatefulWidget {
  const PairForm({super.key, required this.session});
  final AppSession session;
  @override
  State<PairForm> createState() => _PairFormState();
}

class _PairFormState extends State<PairForm> {
  static const _scanner = MethodChannel('sailry/pairing_scanner');
  final _form = GlobalKey<FormState>();
  final _ticket = TextEditingController();
  final _pin = TextEditingController();
  _PairMode _mode = _PairMode.ticket;
  bool _busy = false;
  String? _failure;
  String? _failureDetail;
  bool _networkHint = false;

  static const _preflightTimeout = Duration(milliseconds: 2500);

  @override
  void dispose() {
    _ticket.dispose();
    _pin.dispose();
    super.dispose();
  }

  Future<bool> _preflightNetwork(String origin) async {
    try {
      final status = await _scanner
          .invokeMethod<String>(
            'preflightNetwork',
            origin.isEmpty ? null : origin,
          )
          .timeout(_preflightTimeout, onTimeout: () => null);
      return status == 'restricted';
    } on MissingPluginException {
      return false;
    } on PlatformException {
      return false;
    }
  }

  static String? _describeError(Object error) {
    return switch (error) {
      BridgeFailure(:final code, :final message) =>
        message.trim().isEmpty
            ? code
            : (code.trim().isEmpty
                  ? message.trim()
                  : '$code: ${message.trim()}'),
      PlatformException(:final code, :final message) =>
        (message ?? '').trim().isEmpty ? code : '$code: ${message!.trim()}',
      FormatException(:final message) =>
        message.trim().isEmpty ? null : message.trim(),
      _ => error.toString().trim().isEmpty ? null : error.toString().trim(),
    };
  }

  static bool _looksLikeNetworkBlocked(Object error, bool restricted) {
    if (restricted) return true;
    if (error is BridgeFailure) {
      final lower = '${error.code} ${error.message}'.toLowerCase();
      return error.code == 'unavailable' ||
          error.code == 'network' ||
          error.code == 'timeout' ||
          lower.contains('no route to host') ||
          lower.contains('operation not permitted') ||
          lower.contains('unreachable') ||
          lower.contains('timeout') ||
          lower.contains('timed out') ||
          lower.contains('lookup') ||
          lower.contains('dial');
    }
    return false;
  }

  Future<void> _connectManual() async {
    if (_busy || !_form.currentState!.validate()) return;
    setState(() {
      _busy = true;
      _failure = null;
      _failureDetail = null;
      _networkHint = false;
    });
    try {
      final host = _mode == _PairMode.ticket
          ? await widget.session.pair(_ticket.text)
          : await widget.session.pairPin(_pin.text);
      if (mounted) {
        widget.session.selectHost(host.id);
        Navigator.pop(context);
      }
    } catch (error) {
      if (mounted) {
        setState(() {
          _failure = switch (error) {
            BridgeFailure(code: 'wrong_target') => 'pairWrongRole',
            BridgeFailure(code: 'not_found') => 'pairExpired',
            _ => 'pairFailed',
          };
          _failureDetail = _describeError(error);
          _networkHint = _looksLikeNetworkBlocked(error, false);
        });
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _connectScan({bool demo = false}) async {
    if (_busy) return;
    setState(() {
      _busy = true;
      _failure = null;
      _failureDetail = null;
      _networkHint = false;
    });
    var restricted = false;
    try {
      final HostConnection host;
      if (demo) {
        host = await widget.session.pairPin(DemoConnection.pairingCode);
      } else {
        final result = await _scanner.invokeMethod<String>(
          'scan',
          context.tr('pairTitle'),
        );
        if (result == null || !mounted) return;
        final parsed = AppSession.parseDesktopPairingQR(result);
        restricted = await _preflightNetwork(parsed.origin);
        if (!mounted) return;
        host = await widget.session.pairPin(parsed.pin, origin: parsed.origin);
      }
      if (mounted) {
        widget.session.selectHost(host.id);
        Navigator.pop(context);
      }
    } catch (error) {
      if (mounted) {
        setState(() {
          _failure = switch (error) {
            BridgeFailure(code: 'wrong_target') => 'pairWrongRole',
            BridgeFailure(code: 'not_found') => 'pairExpired',
            FormatException() => 'pairInvalid',
            PlatformException(code: 'invalid_qr') => 'pairInvalid',
            PlatformException() ||
            MissingPluginException() => 'pairCameraFailed',
            _ => 'pairFailed',
          };
          _failureDetail = _describeError(error);
          _networkHint = _looksLikeNetworkBlocked(error, restricted);
        });
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Widget _buildInput(BuildContext context) {
    if (_mode == _PairMode.ticket) {
      return TextFormField(
        key: const ValueKey('pair-ticket-input'),
        controller: _ticket,
        enabled: !_busy,
        autofocus: true,
        autocorrect: false,
        enableSuggestions: false,
        minLines: 2,
        maxLines: 4,
        textInputAction: TextInputAction.done,
        decoration: InputDecoration(
          labelText: context.tr('pairTicket'),
          hintText: context.tr('pairTicket'),
        ),
        validator: (value) => (value ?? '').trim().isNotEmpty
            ? null
            : context.tr('pairTicketInvalid'),
        onFieldSubmitted: (_) {
          if (widget.session.ready) _connectManual();
        },
      );
    }
    return LayoutBuilder(
      builder: (context, constraints) {
        final colors = Theme.of(context).colorScheme;
        final pinTheme = PinTheme(
          width: ((constraints.maxWidth - 30) / 6).clamp(28, 52),
          height: 54,
          textStyle: Theme.of(context).textTheme.titleLarge,
          decoration: BoxDecoration(
            color: colors.surfaceContainer,
            borderRadius: BorderRadius.circular(12),
            border: Border.all(color: colors.outlineVariant),
          ),
        );
        return Semantics(
          label: context.tr('pairCode'),
          child: Pinput(
            controller: _pin,
            length: 6,
            showErrorWhenFocused: true,
            defaultPinTheme: pinTheme,
            focusedPinTheme: pinTheme.copyDecorationWith(
              border: Border.all(color: colors.primary),
            ),
            errorPinTheme: pinTheme.copyDecorationWith(
              border: Border.all(color: colors.error),
            ),
            separatorBuilder: (_) => const SizedBox(width: 6),
            enabled: !_busy,
            autofocus: true,
            keyboardType: TextInputType.number,
            textInputAction: TextInputAction.done,
            inputFormatters: [FilteringTextInputFormatter.digitsOnly],
            validator: (value) => RegExp(r'^\d{6}$').hasMatch(value ?? '')
                ? null
                : context.tr('pairCodeInvalid'),
            onSubmitted: (_) {
              if (widget.session.ready) _connectManual();
            },
          ),
        );
      },
    );
  }

  @override
  Widget build(BuildContext context) => ListenableBuilder(
    listenable: widget.session,
    builder: (context, _) {
      final enabled = !_busy && widget.session.ready;
      final scheme = Theme.of(context).colorScheme;
      return Form(
        key: _form,
        child: FormBody(
          children: [
            Segments<_PairMode>(
              values: _PairMode.values,
              selected: _mode,
              expand: true,
              label: (mode) => context.tr(
                mode == _PairMode.ticket ? 'pairTicket' : 'pairCode',
              ),
              onChanged: _busy
                  ? null
                  : (mode) => setState(() {
                      _mode = mode;
                      _failure = null;
                      _failureDetail = null;
                      _networkHint = false;
                    }),
            ),
            _buildInput(context),
            if (_failure != null)
              Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  Text(
                    context.tr(_failure!),
                    style: TextStyle(
                      fontSize: TypeScale.secondary,
                      color: scheme.error,
                    ),
                  ),
                  if (_networkHint) ...[
                    const SizedBox(height: 4),
                    Text(
                      context.tr('pairNetworkHint'),
                      style: TextStyle(
                        fontSize: TypeScale.caption,
                        color: scheme.onSurfaceVariant,
                      ),
                    ),
                  ],
                  if (_failureDetail != null && _failureDetail!.isNotEmpty) ...[
                    const SizedBox(height: 6),
                    Container(
                      padding: const EdgeInsets.symmetric(
                        horizontal: 10,
                        vertical: 8,
                      ),
                      decoration: BoxDecoration(
                        color: scheme.errorContainer.withValues(alpha: 0.25),
                        borderRadius: BorderRadius.circular(8),
                      ),
                      child: SelectableText(
                        _failureDetail!,
                        style: TextStyle(
                          fontSize: TypeScale.caption,
                          color: scheme.onSurfaceVariant,
                          height: 1.35,
                        ),
                      ),
                    ),
                  ],
                ],
              ),
            FilledButton(
              onPressed: enabled ? _connectManual : null,
              child: Text(context.tr(_busy ? 'pairing' : 'confirm')),
            ),
            OutlinedButton.icon(
              onPressed: enabled ? _connectScan : null,
              icon: const Icon(Icons.qr_code_scanner, size: 18),
              label: Text(context.tr('pairAction')),
            ),
            TextButton(
              onPressed: enabled ? () => _connectScan(demo: true) : null,
              child: Text(context.tr('pairDemo')),
            ),
          ],
        ),
      );
    },
  );
}
