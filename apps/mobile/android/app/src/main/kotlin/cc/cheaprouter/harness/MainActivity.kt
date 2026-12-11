package cc.cheaprouter.harness

import ai.sailry.bridge.Native
import com.sailry.mobile.pairing.PairingScannerActivity
import io.flutter.embedding.engine.FlutterEngine

class MainActivity : PairingScannerActivity() {
    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        Native.initialize(applicationContext)
        super.configureFlutterEngine(flutterEngine)
    }
}
